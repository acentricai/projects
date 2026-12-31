//go:build darwin || linux

package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	m "github.com/acentricai/projects/internal/link"
)

func TestShellAndDirectExecution(t *testing.T) {
	dir := t.TempDir()
	d := testDaemon(t, dir)
	check(t, os.Mkdir(filepath.Join(dir, "sub dir"), 0700))
	env := map[string]string{"HOME": dir, "MSG": "hello there"}
	c, err := d.Bash(t.Context(), "printf '%s' \"$MSG\"; echo yes > marker; exit 19",
		m.RunOptions{ID: "../opaque/key", Cwd: "~/sub dir", Env: env, Wait: 5 * time.Second})
	check(t, err)
	if c.State != m.Exited || *c.Result.ExitCode != 19 || string(c.Result.Tail) != "hello there" || c.Result.Lines != 1 || c.Result.Bytes != 11 {
		t.Fatalf("unexpected result: %+v", c)
	}
	if !strings.HasPrefix(c.LogPath, d.root+string(os.PathSeparator)) {
		t.Fatal("log outside commands directory")
	}
	_, err = os.Stat(filepath.Join(dir, "sub dir", "marker"))
	check(t, err)
	literal := "$(echo x); * '$MSG' \n"
	c, err = d.Exec(t.Context(), "printf", []string{"%s|%s", literal, ""}, m.RunOptions{ID: "direct", Wait: 5 * time.Second})
	check(t, err)
	if c.State != m.Exited || string(c.Result.Tail) != literal+"|" {
		t.Fatalf("literal args changed: %+v", c.Result)
	}
	payload := bytes.Repeat([]byte{'a', 0, 0xff, '\n'}, 50000)
	c, err = d.Exec(t.Context(), "/bin/cat", nil, m.RunOptions{ID: "binary", Stdin: payload, Wait: 5 * time.Second})
	check(t, err)
	if c.State != m.Exited || !bytes.Equal(c.Result.Tail, payload[len(payload)-m.MaxTailBytes:]) || c.Result.Lines != 50000 {
		t.Fatalf("bad binary result for %s", c.ID)
	}
	if !bytes.Equal(payload, output(t, d, c.ID, m.OutputOptions{Stream: m.Stdout})) {
		t.Fatal("binary input didn't round trip")
	}

}

func TestConcurrentRetriesAndConflicts(t *testing.T) {
	dir := t.TempDir()
	d := testDaemon(t, dir)
	opts := m.RunOptions{ID: "retry", Cwd: dir, Env: map[string]string{"A": "env-secret", "B": "b"}, Stdin: []byte("stdin-secret"), Timeout: 3 * time.Second}
	const script = "echo once >> runs; sleep 0.1 # script-secret"
	errs := make(chan error, 20)
	for i := 0; i < cap(errs); i++ {
		go func() { _, err := d.Bash(t.Context(), script, opts); errs <- err }()
	}
	for i := 0; i < cap(errs); i++ {
		check(t, <-errs)
	}
	opts.Wait = 5 * time.Second
	c, err := testDaemon(t, dir).Bash(t.Context(), script, opts)
	check(t, err)
	if c.State != m.Exited {
		t.Fatal(c)
	}
	data, err := os.ReadFile(filepath.Join(dir, "runs"))
	check(t, err)
	if string(data) != "once\n" {
		t.Fatalf("duplicate execution: %q", data)
	}
	meta, err := os.ReadFile(d.job(opts.ID).path("state.json"))
	check(t, err)
	if bytes.Contains(meta, []byte("secret")) {
		t.Fatal("persisted command input")
	}
	for _, change := range []func(*m.RunOptions){
		func(o *m.RunOptions) { o.Timeout++ }, func(o *m.RunOptions) { o.Cwd = "/" },
		func(o *m.RunOptions) { o.Stdin = nil }, func(o *m.RunOptions) { o.Env = nil },
	} {
		other := opts
		change(&other)
		if _, err := d.Bash(t.Context(), script, other); !errors.Is(err, m.ErrConflict) {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(t.Context(), "/bin/bash", []string{"-c", script}, opts); !errors.Is(err, m.ErrConflict) {
		t.Fatal(err)
	}
}

func TestLiveOutputAndCancellation(t *testing.T) {
	dir := t.TempDir()
	d := testDaemon(t, dir)
	c, err := d.Bash(t.Context(), "printf first; while [ ! -f go ]; do sleep .02; done; printf second; printf err >&2", m.RunOptions{ID: "live", Cwd: dir, Wait: 10 * time.Millisecond, Timeout: 10 * time.Second})
	check(t, err)
	if c.State != m.Running {
		t.Fatal(c)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	r, err := d.OpenOutput(ctx, c.ID, m.OutputOptions{Follow: true})
	check(t, err)
	defer r.Close()
	p := make([]byte, 5)
	_, err = io.ReadFull(r, p)
	check(t, err)
	if string(p) != "first" {
		t.Fatal(string(p))
	}
	snap, err := d.OpenOutput(ctx, c.ID, m.OutputOptions{Offset: 2})
	check(t, err)
	defer snap.Close()
	blocked, err := d.OpenOutput(ctx, c.ID, m.OutputOptions{Follow: true, Offset: 5})
	check(t, err)
	unblocked := make(chan error, 1)
	go func() { _, err := blocked.Read(make([]byte, 1)); unblocked <- err }()
	check(t, blocked.Close())
	select {
	case err := <-unblocked:
		if !errors.Is(err, os.ErrClosed) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("Close did not unblock Read")
	}
	cancel()
	if _, err := r.Read(p); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := d.WaitCommand(ctx, c.ID, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	// Open the snapshot with a live context so it can be read after exit.
	snapshot, err := d.OpenOutput(t.Context(), c.ID, m.OutputOptions{Offset: 2})
	check(t, err)
	defer snapshot.Close()
	check(t, os.WriteFile(filepath.Join(dir, "go"), nil, 0600))
	if got := output(t, d, c.ID, m.OutputOptions{Offset: 5, Follow: true, Stream: m.Stdout}); string(got) != "second" {
		t.Fatalf("resume: %q", got)
	}
	if got := output(t, d, c.ID, m.OutputOptions{Stream: m.Stderr}); string(got) != "err" {
		t.Fatalf("stderr: %q", got)
	}
	if got, err := io.ReadAll(snapshot); err != nil || string(got) != "rst" {
		t.Fatalf("snapshot: %q %v", got, err)
	}
	if _, err := snap.Read(p); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	c = ended(t, d, c.ID)
	if *c.Result.ExitCode != 0 || c.Result.Bytes != 14 {
		t.Fatal(c.Result)
	}
}

const restartScript = "echo started; while [ ! -f release ]; do sleep .02; done; echo finished"

func TestCommandSurvivesDaemonDeath(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	check(t, err)
	parent := exec.Command(exe, "__submit", dir)
	check(t, parent.Start())
	defer parent.Process.Kill()
	d := testDaemon(t, dir)
	waitFor(t, func() bool {
		c, err := d.WaitCommand(t.Context(), "durable", 0)
		if err != nil || c.State != m.Running {
			return false
		}
		log, _ := os.ReadFile(c.LogPath)
		return string(log) == "started\n"
	})
	check(t, parent.Process.Kill())
	if parent.Wait() == nil {
		t.Fatal("submitting process was expected to be killed")
	}
	d = testDaemon(t, dir)
	c, err := d.WaitCommand(t.Context(), "durable", 0)
	check(t, err)
	if c.State != m.Running {
		t.Fatalf("command did not survive: %+v", c)
	}
	check(t, os.WriteFile(filepath.Join(dir, "release"), nil, 0600))
	c = ended(t, d, c.ID)
	if c.State != m.Exited || string(c.Result.Tail) != "started\nfinished\n" {
		t.Fatal(c.Result)
	}
}

func TestStopAndTimeout(t *testing.T) {
	d := testDaemon(t, t.TempDir())
	c, err := d.Bash(t.Context(), "sleep 20", m.RunOptions{ID: "deadline", Timeout: 120 * time.Millisecond, Wait: 4 * time.Second})
	check(t, err)
	if c.State != m.Stopped || c.Result.StoppedBy != m.StopTimeout {
		t.Fatal(c)
	}
	dir := t.TempDir()
	script := "trap '' TERM; (sleep 6; touch escaped) & echo ready; wait"
	c, err = d.Bash(t.Context(), script, m.RunOptions{ID: "stop", Cwd: dir, Timeout: 6 * time.Second})
	check(t, err)
	waitFor(t, func() bool { b, _ := os.ReadFile(c.LogPath); return string(b) == "ready\n" })
	for range 2 {
		check(t, d.StopCommand(t.Context(), c.ID))
	}
	c = ended(t, d, c.ID)
	if c.State != m.Stopped || c.Result.StoppedBy != m.StopRequested || *c.Result.ExitCode != 137 {
		t.Fatal(c.Result)
	}
	check(t, d.StopCommand(t.Context(), c.ID))
	if delay := time.Until(c.StartedAt.Add(6300 * time.Millisecond)); delay > 0 {
		time.Sleep(delay)
	}
	if _, err := os.Stat(filepath.Join(dir, "escaped")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("descendant escaped stop")
	}
}

func TestRejectedAndUnknown(t *testing.T) {
	d := testDaemon(t, t.TempDir())
	ctx := t.Context()
	_, err := d.Bash(ctx, "", m.RunOptions{ID: "bad"})
	if !errors.Is(err, m.ErrInvalid) {
		t.Fatal(err)
	}
	_, err = d.Exec(ctx, "/does/not/exist", nil, m.RunOptions{ID: "bad"})
	if !errors.Is(err, m.ErrNotFound) {
		t.Fatal(err)
	}
	_, err = d.Exec(ctx, "/bin/true", nil, m.RunOptions{ID: "bad", Cwd: "/does/not/exist"})
	if !errors.Is(err, m.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := d.WaitCommand(ctx, "bad", 0); !errors.Is(err, m.ErrNotFound) {
		t.Fatal(err)
	}
	if err := d.StopCommand(ctx, "bad"); !errors.Is(err, m.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := d.OpenOutput(ctx, "bad", m.OutputOptions{}); !errors.Is(err, m.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := d.OpenOutput(ctx, "bad", m.OutputOptions{Stream: "../../x"}); !errors.Is(err, m.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := d.WaitCommand(ctx, "bad", -1); !errors.Is(err, m.ErrInvalid) {
		t.Fatal(err)
	}
	c, err := d.Bash(ctx, "true", m.RunOptions{ID: "bad", Wait: time.Second})
	check(t, err)
	if c.State != m.Exited {
		t.Fatal(c)
	}
}

func TestLostSupervisor(t *testing.T) {
	d := testDaemon(t, t.TempDir())
	j := d.job("lost")
	check(t, os.Mkdir(string(j), 0700))
	check(t, os.WriteFile(j.path("combined.log"), []byte("partial"), 0600))
	check(t, os.Mkdir(j.path("files"), 0700))
	check(t, os.WriteFile(j.path("files/kept"), []byte("ok"), 0600))
	check(t, j.save(record{Command: m.Command{ID: "lost", State: m.Running, LogPath: j.path("combined.log")}}))
	c := ended(t, d, "lost")
	if c.State != m.Lost || c.Result.ExitCode != nil || string(c.Result.Tail) != "partial" {
		t.Fatal(c)
	}
	if len(c.Result.Files) != 1 || c.Result.Files[0] != (m.CommandFile{Path: j.path("files/kept"), Size: 2}) {
		t.Fatal(c.Result.Files)
	}
}

func TestCommandFiles(t *testing.T) {
	d := testDaemon(t, t.TempDir())
	// A caller cannot redirect the directory. Only regular files are listed.
	script := `cd "$TOOLS_FILES_DIR" && mkdir sub empty && printf b > sub/b && printf aa > "a b" && ln -s "a b" link`
	c, err := d.Bash(t.Context(), script, m.RunOptions{ID: "files", Env: map[string]string{m.FilesDirEnv: "/nowhere"}, Wait: 15 * time.Second})
	check(t, err)
	dir := d.job("files").path("files")
	want := []m.CommandFile{{Path: dir + "/a b", Size: 2}, {Path: dir + "/sub/b", Size: 1}}
	if *c.Result.ExitCode != 0 || !slices.Equal(c.Result.Files, want) {
		t.Fatalf("got %+v, want %+v", c.Result, want)
	}
	r, err := d.OpenFile(t.Context(), want[0].Path, 0)
	check(t, err)
	data, err := io.ReadAll(r)
	check(t, err)
	check(t, r.Close())
	if string(data) != "aa" {
		t.Fatalf("read %q", data)
	}
	// The listing is stored, so later snapshots agree after the file changes.
	check(t, os.Remove(want[0].Path))
	again, err := d.WaitCommand(t.Context(), "files", 0)
	check(t, err)
	if !slices.Equal(again.Result.Files, want) {
		t.Fatal(again.Result.Files)
	}

	c, err = d.Bash(t.Context(), `test -d "$TOOLS_FILES_DIR"`, m.RunOptions{ID: "none", Wait: 15 * time.Second})
	check(t, err)
	if *c.Result.ExitCode != 0 || c.Result.Files != nil {
		t.Fatalf("unexpected result: %+v", c.Result)
	}
	if _, err := os.Stat(d.job("none").path("files")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("empty files directory kept", err)
	}
}

func TestCapturedSummaryMatchesRecovery(t *testing.T) {
	j := job(t.TempDir())
	c, err := newCapture(j, 2*m.MaxTailBytes+3)
	check(t, err)
	defer c.close()
	path := j.path("combined.log")
	compare := func() {
		t.Helper()
		got, err := summarize(path, c.counts)
		check(t, err)
		want, err := summarize(path, logCounts{})
		check(t, err)
		if got.Bytes != want.Bytes || got.Lines != want.Lines || !bytes.Equal(got.Tail, want.Tail) {
			t.Fatalf("capture and recovery disagree at %d bytes", got.Bytes)
		}
	}
	compare()
	out, stderr := streamWriter{c, c.stdout}, streamWriter{c, c.stderr}
	_, err = out.Write(bytes.Repeat([]byte("a\n"), m.MaxTailBytes))
	check(t, err)
	compare()
	_, err = stderr.Write([]byte("x\ny\nz")) // only the first three bytes fit
	check(t, err)
	compare()
	check(t, os.Truncate(path, 1))
	compare()
}

func TestSharedOutputLimit(t *testing.T) {
	j := job(t.TempDir())
	c, err := newCapture(j, 1024)
	check(t, err)
	defer c.close()
	var wg sync.WaitGroup
	for _, f := range []*os.File{c.stdout, c.stderr} {
		wg.Go(func() {
			w := streamWriter{c, f}
			_, err := fmt.Fprint(w, strings.Repeat("x", 777))
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	select {
	case <-c.halt:
	default:
		t.Fatal("limit not signaled")
	}
	result, err := summarize(j.path("combined.log"), c.counts)
	check(t, err)
	if result.Bytes != 1024 {
		t.Fatal(result)
	}
}

// Canceling an in-flight wait should leave both the job and concurrent jobs alone.
func TestIndependentWaits(t *testing.T) {
	dir := t.TempDir()
	d := testDaemon(t, dir)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := make(chan error, 1)
	go func() {
		_, err := d.Bash(ctx, restartScript, m.RunOptions{ID: "first", Cwd: dir, Wait: time.Minute, Timeout: 10 * time.Second})
		first <- err
	}()
	waitFor(t, func() bool {
		c, err := d.WaitCommand(t.Context(), "first", 0)
		return err == nil && c.State == m.Running
	})
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("submit: %v", err)
	}
	second, err := d.Exec(t.Context(), "/bin/echo", []string{"second"}, m.RunOptions{ID: "second", Wait: 3 * time.Second})
	check(t, err)
	if second.State != m.Exited || string(second.Result.Tail) != "second\n" {
		t.Fatal(second)
	}
	cmd, err := d.WaitCommand(t.Context(), "first", 25*time.Millisecond)
	check(t, err)
	if cmd.State != m.Running {
		t.Fatalf("canceling wait changed command state: %s", cmd.State)
	}
	check(t, os.WriteFile(filepath.Join(dir, "release"), nil, 0600))
	if got := ended(t, d, "first"); got.State != m.Exited || *got.Result.ExitCode != 0 {
		t.Fatal(got)
	}
}

func TestOutputLimitStopsProcess(t *testing.T) {
	// Use a small capture limit to test the same process-group stop path
	// without writing hundreds of MiB on each test run.
	j := job(t.TempDir())
	cap, err := newCapture(j, 8192)
	check(t, err)
	defer cap.close()
	cmd := exec.Command("/bin/bash", "-c", "while :; do echo hello; echo world >&2; done")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdout = streamWriter{cap, cap.stdout}
	cmd.Stderr = streamWriter{cap, cap.stderr}
	check(t, cmd.Start())
	if got := monitor(j, cmd, time.Now(), 3*time.Second, cap); got != m.StopOutputLimit {
		t.Fatal(got)
	}
	result, err := summarize(j.path("combined.log"), cap.counts)
	check(t, err)
	if result.Bytes != 8192 {
		t.Fatal(result)
	}
}

func TestOutputWriteFailure(t *testing.T) {
	j := job(t.TempDir())
	c, err := newCapture(j, 1024)
	check(t, err)
	defer c.close()
	check(t, c.stdout.Close())
	w := streamWriter{c, c.stdout}
	_, err = w.Write([]byte("partial"))
	check(t, err)
	select {
	case <-c.halt:
		if c.writeErr == nil {
			t.Fatal("capture failed without an error")
		}
	default:
		t.Fatal("capture failure did not request termination")
	}
}

func TestSupervisorOutlivesLock(t *testing.T) {
	dir := t.TempDir()
	d := testDaemon(t, dir)
	j := d.job("wake")
	check(t, os.Mkdir(string(j), 0700))
	lock, err := j.tryLock()
	check(t, err)
	defer lock.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	done, err := d.launch(ctx, j, lock, invocation{ID: "wake", Program: "/bin/bash", Args: []string{"-c", restartScript}, Cwd: dir, Timeout: 10 * time.Second})
	check(t, err)
	// Force the cold-resume observation: lock available, supervisor alive.
	check(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_UN))
	before, err := d.WaitCommand(ctx, "wake", 0)
	check(t, err)
	if err := d.ForgetCommand(ctx, "wake"); !errors.Is(err, m.ErrConflict) {
		t.Fatal("forgot a live supervisor", err)
	}
	check(t, os.WriteFile(filepath.Join(dir, "release"), nil, 0600))
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	after := ended(t, d, "wake")
	if before.State != m.Running || after.State != m.Exited || string(after.Result.Tail) != "started\nfinished\n" {
		t.Fatalf("before: %s, after: %s (%q)", before.State, after.State, after.Result.Tail)
	}
}

func TestReapedSupervisorIsLost(t *testing.T) {
	dir := t.TempDir()
	d := testDaemon(t, dir)
	// The child kills only its own supervisor, after startup was acknowledged.
	c, err := d.Bash(t.Context(), `while [ ! -f release ]; do sleep .02; done; kill -KILL "$PPID"`, m.RunOptions{ID: "crash", Cwd: dir, Timeout: 10 * time.Second})
	check(t, err)
	if c.State != m.Running {
		t.Fatal(c.State)
	}
	check(t, os.WriteFile(filepath.Join(dir, "release"), nil, 0600))
	c, err = d.WaitCommand(t.Context(), c.ID, 5*time.Second)
	check(t, err)
	if c.State != m.Lost {
		t.Fatal(c.State)
	}
}
