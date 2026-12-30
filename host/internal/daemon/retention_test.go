//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	m "github.com/acentricai/projects/internal/link"
)

func TestForgetCommand(t *testing.T) {
	d := testDaemon(t, t.TempDir())
	ctx := t.Context()
	busy, err := d.Bash(ctx, "sleep 30", m.RunOptions{ID: "busy"})
	check(t, err)
	if err := d.ForgetCommand(ctx, busy.ID); !errors.Is(err, m.ErrConflict) {
		t.Fatal("forgot a running command", err)
	}
	check(t, d.StopCommand(ctx, busy.ID))
	ended(t, d, busy.ID)

	// The record, output and files go, including a directory left read-only.
	script := `cd "$REMOTE_MACHINE_FILES_DIR" && mkdir locked && echo x > locked/x && chmod 500 locked`
	_, err = d.Bash(ctx, script, m.RunOptions{ID: "done", Wait: 15 * time.Second})
	check(t, err)
	check(t, d.ForgetCommand(ctx, "done"))
	for _, id := range []m.CommandID{"done", "never"} {
		if _, err := d.WaitCommand(ctx, id, 0); !errors.Is(err, m.ErrNotFound) {
			t.Fatal(id, err)
		}
		if err := d.ForgetCommand(ctx, id); !errors.Is(err, m.ErrNotFound) {
			t.Fatal(id, err)
		}
	}
	// The ID starts a new command with nothing left from the old one.
	again, err := d.Bash(ctx, "echo again", m.RunOptions{ID: "done", Wait: 15 * time.Second})
	check(t, err)
	if string(again.Result.Tail) != "again\n" || again.Result.Files != nil {
		t.Fatalf("stale record: %+v", again.Result)
	}
	check(t, d.ForgetCommand(ctx, busy.ID))
	if entries, err := os.ReadDir(d.root); err != nil || len(entries) != 1 {
		t.Fatal("left behind", entries, err)
	}
}

// A new command with a forgotten ID never shares a directory with the old
// one. A caller still waiting when its command is forgotten sees ErrNotFound.
func TestForgetWhileSubmitting(t *testing.T) {
	d := testDaemon(t, t.TempDir())
	ctx := t.Context()
	failed := make(chan error, 1)
	go func() {
		defer close(failed)
		for range 40 {
			c, err := d.Exec(ctx, "/bin/echo", []string{"once"}, m.RunOptions{ID: "race", Wait: 15 * time.Second})
			if errors.Is(err, m.ErrNotFound) {
				continue
			}
			if err == nil && (c.State != m.Exited || string(c.Result.Tail) != "once\n") {
				err = errors.New("unexpected result " + string(c.State) + " " + string(c.Result.Tail))
			}
			if err != nil {
				failed <- err
				return
			}
		}
	}()
	for running := true; running; {
		select {
		case err := <-failed:
			check(t, err)
			running = false
		default:
			if err := d.ForgetCommand(ctx, "race"); err != nil && !errors.Is(err, m.ErrConflict) && !errors.Is(err, m.ErrNotFound) {
				t.Fatal(err)
			}
		}
	}
	if err := d.ForgetCommand(ctx, "race"); err != nil && !errors.Is(err, m.ErrNotFound) {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(d.root); err != nil || len(entries) != 0 {
		t.Fatal("left behind", entries, err)
	}
}

func TestCommandExpiry(t *testing.T) {
	d := testDaemon(t, t.TempDir())
	ctx := t.Context()
	for _, id := range []m.CommandID{"old", "fresh"} {
		_, err := d.Bash(ctx, "true", m.RunOptions{ID: id, Wait: 15 * time.Second})
		check(t, err)
	}
	_, err := d.Bash(ctx, "sleep 30", m.RunOptions{ID: "busy"})
	check(t, err)
	defer d.StopCommand(context.Background(), "busy")
	waitFor(t, func() bool {
		c, err := d.WaitCommand(ctx, "busy", 0)
		return err == nil && c.State == m.Running
	})
	// A supervisor that died without recording an outcome.
	lost := d.job("lost")
	check(t, os.Mkdir(string(lost), 0700))
	check(t, lost.save(record{Command: m.Command{ID: "lost", State: m.Running, LogPath: lost.path("combined.log")}}))
	// A launch that never published a record, and a removal cut short.
	if _, err := d.Exec(ctx, "/nonexistent/program", nil, m.RunOptions{ID: "failed"}); !errors.Is(err, m.ErrNotFound) {
		t.Fatal(err)
	}
	// The supervisor reports the failure before it exits, and holds the
	// command's lock until then. A sweep leaves a locked command alone.
	waitFor(t, func() bool {
		lock, err := d.job("failed").tryLock()
		if lock != nil {
			lock.Close()
		}
		return err == nil && lock != nil
	})
	gone := string(d.job("removed")) + goneSuffix
	check(t, os.MkdirAll(gone+"/files", 0700))

	past := time.Now().Add(-DefaultCommandRetention - time.Hour)
	age := func(paths ...string) {
		t.Helper()
		for _, path := range paths {
			check(t, os.Chtimes(path, past, past))
		}
	}
	cutoff := func() time.Time { return time.Now().Add(-DefaultCommandRetention) }
	state := func(id m.CommandID) m.CommandState {
		t.Helper()
		c, err := d.WaitCommand(ctx, id, 0)
		if errors.Is(err, m.ErrNotFound) {
			return ""
		}
		check(t, err)
		return c.State
	}
	age(d.job("old").path("state.json"), d.job("busy").path("state.json"), lost.path("state.json"), string(d.job("failed")))
	d.expireCommands(cutoff())
	if state("old") != "" || state("fresh") != m.Exited || state("busy") != m.Running {
		t.Fatal("expired the wrong commands", state("old"), state("fresh"), state("busy"))
	}
	// Losing the command is news. The sweep records it, and the record
	// expires a full period later.
	if r, err := lost.read(); err != nil || r.Command.State != m.Lost {
		t.Fatal("unreported loss removed or left unrecorded", r.Command.State, err)
	}
	for _, path := range []string{gone, string(d.job("failed"))} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("kept", path, err)
		}
	}
	age(lost.path("state.json"))
	d.expireCommands(cutoff())
	if state("lost") != "" {
		t.Fatal("kept an expired loss")
	}
}

func TestRetentionSweep(t *testing.T) {
	sweepDelay, sweepInterval = 10*time.Millisecond, 10*time.Millisecond
	defer func() { sweepDelay, sweepInterval = time.Minute, time.Hour }()
	d := testDaemon(t, t.TempDir())
	ctx := t.Context()
	if err := d.SetCommandRetention(-time.Second); !errors.Is(err, m.ErrInvalid) {
		t.Fatal(err)
	}
	check(t, d.SetCommandRetention(0))
	_, err := d.Bash(ctx, "true", m.RunOptions{ID: "kept", Wait: 15 * time.Second})
	check(t, err)
	past := time.Now().Add(-48 * time.Hour)
	check(t, os.Chtimes(d.job("kept").path("state.json"), past, past))
	time.Sleep(100 * time.Millisecond)
	if _, err := d.WaitCommand(ctx, "kept", 0); err != nil {
		t.Fatal("zero retention removed a command", err)
	}
	check(t, d.SetCommandRetention(time.Hour))
	waitFor(t, func() bool {
		_, err := d.WaitCommand(ctx, "kept", 0)
		return errors.Is(err, m.ErrNotFound)
	})
	check(t, d.Close())
	check(t, d.Close())
	select {
	case <-d.swept:
	default:
		t.Fatal("sweep outlived the daemon")
	}
}
