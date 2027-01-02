package machines_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/tools"
	"github.com/acentricai/projects/internal/link"
)

// Only the service manager and Boat's remote shell are substituted. Each
// actual published binary serves tools and authenticates a WebSocket.
func TestHostUpgradeAcrossReleases(t *testing.T) {
	if testing.Short() {
		t.Skip("builds two releases")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	base := storetest.Dir(t)
	root := filepath.Join(base, "host")
	build := func(v string) string {
		dir := t.TempDir()
		cmd := exec.CommandContext(ctx, "go", "run", "./deploy/host", "-out", dir, "-version", v, "-platforms", "linux-amd64")
		cmd.Dir = "../../.."
		check(cmd.Run())
		return dir
	}
	old, newer := build("v1.0.0"), build("v1.1.0")
	db := storetest.Open(t, events.Schema, hosts.Schema, places.Schema, machines.Schema)
	identity := storetest.Dir(t)
	svc, err := hosts.New(db, identity)
	check(err)
	check(svc.Start(ctx, hosts.Endpoints{Tools: tools.New().Serve}))
	defer func() { svc.Close() }()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	check(err)
	addr := ln.Addr().String()
	check(ln.Close())
	spec := hosts.Spec{Target: "test", Root: root, Name: "test", Scope: "user", Mode: "websocket", Address: addr, Endpoint: "ws://" + addr}
	// Never touch the real service manager or user configuration.
	check(os.WriteFile(filepath.Join(base, "loginctl"), []byte("#!/bin/sh\necho yes\n"), 0700))
	check(os.WriteFile(filepath.Join(base, "systemctl"), []byte(`#!/bin/sh
set -eu
pidfile=$HOME/pid
alive() { [ -f "$pidfile" ] && [ "$(readlink "/proc/$(cat "$pidfile")/exe")" = "$HOME/host/libexec/host" ]; }
case "$2" in
 is-active) alive ;;
 enable) "$HOME/host/libexec/host" run -state "$HOME/host/state" </dev/null >/dev/null 2>&1 & echo $! > "$pidfile" ;;
 stop) if alive; then kill -TERM "$(cat "$pidfile")"; while alive; do sleep .02; done; fi ;;
esac
`), 0700))
	run := func(ctx context.Context, script string, stdin []byte) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
		cmd.Env = []string{"HOME=" + base, "PATH=" + base + ":/usr/bin:/bin"}
		cmd.Dir = base
		cmd.Stdin = bytes.NewReader(stdin)
		return cmd.Output()
	}
	defer func() {
		_ = os.WriteFile(filepath.Join(base, "release"), nil, 0600)
		c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = run(c, "systemctl --user stop", nil)
	}()
	deploy := &hosts.Deployer{Core: svc, Dir: old}
	install := func(version string) (result hosts.Status, err error) {
		spec.Version = version
		err = deploy.Deploy(ctx, run, spec, func(ctx context.Context, reg hosts.Registration) error {
			var err error
			result, err = svc.Accept(ctx, reg, version)
			return err
		})
		return result, err
	}
	first, err := install("v1.0.0")
	check(err)
	host, err := svc.Machine(first.ID)
	check(err)
	cmd, err := host.Bash(ctx, `printf before; while [ ! -f "$TEST_ROOT/release" ]; do sleep .05; done; printf after`, link.RunOptions{ID: "test-running", Env: map[string]string{"TEST_ROOT": base}, Timeout: time.Minute})
	check(err)
	if cmd.State.Done() {
		t.Fatal("command did not stay alive")
	}
	deploy.Dir = newer
	waitFor := func(version string) {
		t.Helper()
		check(svc.Refresh(first.ID))
		deadline := time.After(15 * time.Second)
		for {
			st, err := svc.Status(first.ID)
			check(err)
			if st.Ready && st.Version == version {
				return
			}
			select {
			case <-deadline:
				t.Fatal("Host did not reconnect with expected version", version)
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	// An abort after replacement must restore the previous service without
	// deleting its identity or interrupting the independent supervisor.
	rejected := errors.New("reject this upgrade")
	spec.Version = "v1.1.0"
	err = deploy.Deploy(ctx, run, spec, func(context.Context, hosts.Registration) error { return rejected })
	if !errors.Is(err, rejected) {
		t.Fatal("installation should roll back", err)
	}
	waitFor("v1.0.0")
	second, err := install("v1.1.0")
	check(err)
	if second.ID != first.ID || second.Version != "v1.1.0" || first.Version != "v1.0.0" {
		t.Fatal("upgrade did not preserve the binding")
	}
	check(os.WriteFile(filepath.Join(base, "release"), nil, 0600))
	result, err := host.WaitCommand(ctx, cmd.ID, 10*time.Second)
	check(err)
	if result.State != link.Exited || string(result.Result.Tail) != "beforeafter" {
		t.Fatal("command did not survive the upgrade", result.State)
	}
	// Roll Core back: its bundle is older than the Host. It must still be
	// able to read the earlier result and probe tools after reconnecting.
	svc.Close()
	next, err := hosts.New(db, identity)
	check(err)
	svc = next
	check(svc.Start(ctx, hosts.Endpoints{Tools: tools.New().Serve}))
	waitFor("v1.1.0")
	deploy = &hosts.Deployer{Core: svc, Dir: old}
	ms := machines.New(db, events.New(), svc, placestest.Config())
	check(db.Write(ctx, func(tx *store.Tx) error {
		m, err := ms.Reserve(tx, machines.Spec{})
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE machines SET host=?,environment='test',version=?,state='attached' WHERE id=?`, first.ID, second.Version, m)
		return err
	}))
	check(ms.Start(ctx, machines.Handlers{Installer: machines.Deployment{Deployer: deploy}}))
	defer ms.Close()
	check(svc.Probe(ctx, first.ID))
	current, err := svc.Machine(first.ID)
	check(err)
	saved, err := current.WaitCommand(ctx, cmd.ID, 0)
	check(err)
	if saved.State != link.Exited || string(saved.Result.Tail) != "beforeafter" {
		t.Fatal("lost saved output after Core rollback")
	}
	st, err := svc.Status(first.ID)
	check(err)
	if st.Version != second.Version || !st.Ready {
		t.Fatal("rolled back Host")
	}
}
