//go:build darwin || linux

package linktest

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/remote"
	"github.com/acentricai/projects/internal/link/transport"
	"golang.org/x/sys/unix"

	"github.com/acentricai/projects/host/internal/daemon"
	m "github.com/acentricai/projects/internal/link"
)

// Exit after the daemon commits the command but before the server can
// acknowledge it. Record calls separately from the command's side effects.
type crashingHost struct {
	*daemon.Daemon
	dir string
}

func (d crashingHost) Bash(ctx context.Context, script string, opts m.RunOptions) (m.Command, error) {
	f, err := os.OpenFile(filepath.Join(d.dir, "submissions"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		return m.Command{}, err
	}
	_, err = f.WriteString("call\n")
	f.Close()
	if err != nil {
		return m.Command{}, err
	}
	cmd, err := d.Daemon.Bash(ctx, script, opts)
	if err == nil && os.Getenv("RM_EXIT_BEFORE_REPLY") == "1" {
		os.Exit(23)
	}
	return cmd, err
}

func TestManagerLostReply(t *testing.T) {
	exe, err := os.Executable()
	check(t, err)
	if dir := os.Getenv("RM_TEST_RESTART_DIR"); dir != "" {
		d, err := daemon.Open(dir, exe)
		check(t, err)
		defer d.Close()
		file := os.NewFile(3, "session")
		conn, err := net.FileConn(file)
		file.Close()
		check(t, err)
		session, err := transport.ReverseServer(t.Context(), conn, d.Identity(), d.Info().ID, identity.PeerID(os.Getenv("TEST_CORE_ID")))
		check(t, err)
		check(t, remote.Serve(t.Context(), session, crashingHost{d, dir}))
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	d, err := daemon.Open(dir, exe)
	check(t, err)
	core := enrolled(t, d)
	h := track(t, core, d, &remote.State{})
	check(t, d.Close())

	start := func(crash string) *exec.Cmd {
		fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
		check(t, err)
		local := os.NewFile(uintptr(fds[0]), "client")
		defer local.Close()
		file := os.NewFile(uintptr(fds[1]), "server")
		defer file.Close()
		conn, err := net.FileConn(local)
		check(t, err)
		child := exec.CommandContext(ctx, exe, "-test.run=^TestManagerLostReply$")
		child.Env = append(os.Environ(), "TEST_CORE_ID="+string(core.Peer().ID), "RM_TEST_RESTART_DIR="+dir, "RM_EXIT_BEFORE_REPLY="+crash)
		child.ExtraFiles = []*os.File{file}
		child.Stderr = os.Stderr
		check(t, child.Start())
		t.Cleanup(func() {
			if child.ProcessState == nil {
				child.Process.Kill()
				child.Wait()
			}
		})
		check(t, h.Accept(conn))
		return child
	}
	child := start("1")
	opts := m.RunOptions{ID: "lost-reply", Wait: 4 * time.Second, Cwd: dir}
	const script = "echo side-effect >>runs; printf committed"
	_, err = h.Bash(ctx, script, opts)
	expect(t, err, m.ErrOffline)
	var exit *exec.ExitError
	if err := child.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 23 {
		t.Fatalf("daemon failed: %v", err)
	}
	waitStatus(t, h, func(s remote.Status) bool { return !s.Info.Online })
	start("0")
	recovered, err := h.WaitCommand(ctx, opts.ID, 3*time.Second)
	check(t, err)
	if recovered.State != m.Exited || string(recovered.Result.Tail) != "committed" {
		t.Fatal(recovered)
	}
	assertFile := func(name, want string) {
		t.Helper()
		got, err := os.ReadFile(filepath.Join(dir, name))
		check(t, err)
		if string(got) != want {
			t.Fatalf("%s: %q, want %q", name, got, want)
		}
	}
	assertFile("submissions", "call\n")
	_, err = h.Bash(ctx, script, opts)
	check(t, err)
	assertFile("submissions", "call\ncall\n")
	assertFile("runs", "side-effect\n")
}
