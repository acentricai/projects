//go:build darwin || linux

package linktest

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/host/internal/daemon"
	m "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/remote"
	"github.com/acentricai/projects/internal/link/transport"
)

func waitStatus(t *testing.T, h *remote.ManagedMachine, ready func(remote.Status) bool) remote.Status {
	t.Helper()
	timeout := time.After(9 * time.Second)
	for {
		s := h.Status()
		if ready(s) {
			return s
		}
		select {
		case <-s.Changed:
		case <-timeout:
			t.Fatalf("status timed out: %+v", h.Status())
		case <-h.Done():
			t.Fatal("machine closed")
		}
	}
}

func track(t *testing.T, core *identity.Identity, d remote.Host, state *remote.State) *remote.ManagedMachine {
	t.Helper()
	if state.Info.ID == "" {
		state.Info.ID = d.Info().ID
	}
	h, err := remote.Track(t.Context(), core, d.Identity().Peer(), *state, func(ctx context.Context, next remote.State) error { *state = next; return nil }, nil)
	check(t, err)
	t.Cleanup(func() { h.Close() })
	return h
}

// A fresh authenticated channel to the same daemon, without a network or sleeps.
func attach(t *testing.T, h *remote.ManagedMachine, core *identity.Identity, d remote.Host) func() {
	t.Helper()
	a, b := net.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	serve := background(func() error {
		session, err := transport.ReverseServer(ctx, b, d.Identity(), d.Info().ID, core.Peer().ID)
		if err != nil {
			return err
		}
		return remote.Serve(ctx, session, d)
	})
	check(t, h.Accept(a))
	return func() {
		cancel()
		expect(t, await(t, serve), context.Canceled)
		waitStatus(t, h, func(s remote.Status) bool { return !s.Info.Online })
	}
}

func TestManagerFailover(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	d := host(t)
	core := enrolled(t, d)
	h := track(t, core, d, &remote.State{})
	stop := attach(t, h, core, d)
	initial := h.Status()
	dir := t.TempDir()
	script := "echo run >>runs; printf start; until test -f release; do sleep 0.05; done; printf finish"
	opts := m.RunOptions{ID: "once", Cwd: dir, Timeout: 16 * time.Second}
	cmd, err := h.Bash(ctx, script, opts)
	check(t, err)
	defer d.StopCommand(context.Background(), cmd.ID)
	out, err := h.OpenOutput(ctx, cmd.ID, m.OutputOptions{Follow: true, Offset: 2})
	check(t, err)
	defer out.Close()
	readExact(t, out, "art")
	var tail []byte
	read := background(func() error {
		var err error
		tail, err = io.ReadAll(out)
		return err
	})
	var result m.Command
	wait := background(func() error {
		var err error
		result, err = h.WaitCommand(ctx, cmd.ID, 12*time.Second)
		return err
	})
	term, err := h.OpenTerminal(ctx, m.TerminalOptions{Command: "stty -echo; printf ready; read x; printf %s \"$x\""})
	check(t, err)
	defer term.Close()
	readExact(t, term, "ready")
	stop()
	attach(t, h, core, d)
	if h.Status().Generation <= initial.Generation {
		t.Fatal("stale session")
	}
	_, err = term.Wait(ctx)
	expect(t, err, m.ErrOffline)
	attached, err := h.AttachTerminal(ctx, term.Info().ID)
	check(t, err)
	defer attached.Close()
	readExact(t, attached, "ready")

	check(t, attached.Resize(ctx, m.TerminalSize{Cols: 100, Rows: 30}))
	_, err = io.WriteString(attached, "ok\n")
	check(t, err)
	readExact(t, attached, "ok")

	check(t, put(ctx, h, filepath.Join(dir, "release"), strings.NewReader("")))
	check(t, await(t, read))
	check(t, await(t, wait))
	if string(tail) != "finish" || result.State != m.Exited || string(result.Result.Tail) != "startfinish" {
		t.Fatalf("tail %q, command %+v", tail, result)
	}
	retry, err := h.Bash(ctx, script, opts)
	check(t, err)
	_, err = h.Bash(ctx, "echo different", opts)
	expect(t, err, m.ErrConflict)
	data, err := os.ReadFile(filepath.Join(dir, "runs"))
	check(t, err)
	if string(data) != "run\n" || !retry.StartedAt.Equal(cmd.StartedAt) {
		t.Fatalf("command repeated: %q %+v", data, retry)
	}
}

func TestManagerRestarts(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	machineDir, clientDir := t.TempDir(), t.TempDir()
	exe, err := os.Executable()
	check(t, err)
	openDaemon := func() *daemon.Daemon {
		d, err := daemon.Open(machineDir, exe)
		check(t, err)
		t.Cleanup(func() { d.Close() })
		return d
	}
	d := openDaemon()
	id := d.Info().ID
	core, err := identity.Open(clientDir)
	check(t, err)
	check(t, core.TrustMachine(ctx, id, d.Identity().Peer(), ""))
	check(t, d.Identity().TrustClient(ctx, core.Peer(), ""))
	var state remote.State
	h := track(t, core, d, &state)
	stop := attach(t, h, core, d)
	check(t, h.WaitOnline(ctx))
	cmd, err := h.Bash(ctx, "printf ready; exec sleep 25", m.RunOptions{ID: "stop-me", Timeout: 18 * time.Second})
	check(t, err)
	defer func() { d.StopCommand(context.Background(), cmd.ID) }()
	out, err := h.OpenOutput(ctx, cmd.ID, m.OutputOptions{Follow: true})
	check(t, err)
	readExact(t, out, "ready")
	read := background(func() error { _, err := io.ReadAll(out); return err })
	stop()

	check(t, out.Close())
	expect(t, await(t, read), context.Canceled)
	_, err = h.Exec(ctx, "echo", nil, m.RunOptions{ID: "no-replay"})
	expect(t, err, m.ErrOffline)
	for range 2 {
		check(t, h.StopCommand(ctx, cmd.ID))
	}
	if h.Status().PendingStops != 1 {
		t.Fatal(h.Status())
	}
	cached := d.Info()
	cached.Online = false
	check(t, h.Close())
	check(t, d.Close())
	expect(t, h.StopCommand(ctx, cmd.ID), m.ErrOffline)
	core, err = identity.Open(clientDir)
	check(t, err)
	d = openDaemon()
	restored := track(t, core, d, &state)
	if restored.Info() != cached || restored.Status().PendingStops != 1 {
		t.Fatal("missing offline registration or pending stop")
	}
	attach(t, restored, core, d)
	check(t, restored.WaitOnline(ctx))
	waitStatus(t, restored, func(s remote.Status) bool { return s.PendingStops == 0 })
	result, err := restored.WaitCommand(ctx, cmd.ID, 5*time.Second)
	check(t, err)
	if result.State != m.Stopped || result.Result.StoppedBy != m.StopRequested {
		t.Fatal(result)
	}
	check(t, restored.Close())
	if len(state.Stops) != 0 {
		t.Fatal("stop persisted after delivery")
	}
}
