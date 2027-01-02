package host

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/acentricai/projects/internal/link/identity"
)

func TestRoutes(t *testing.T) {
	for _, address := range []string{"wss://projects.example.test/machine/connect", "ws://127.0.0.1:8080/machine/connect", "ws://localhost", "ws://[::1]:80"} {
		if err := (Route{"reverse-ws", address}).Validate(); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []Route{
		{"websocket", ":1234"}, {"websocket", "hostname:1234"}, {"websocket", "127.0.0.1:65536"},
		{"reverse-ws", "ws://outside.example.test/connect"}, {"reverse-ws", "wss://user@host/connect"},
		{"reverse-ws", "wss://host:65635/connect"}, {"reverse-ws", "wss://host/connect?key=value"},
		{"reverse-ws", "wss://host/connect#"}, {"reverse-ws", "wss://host/connect?"},
		{"reverse", "server:1234"}, {"direct", "127.0.0.1:1234"}, {"unknown", "127.0.0.1:1"},
	} {
		if r.Validate() == nil {
			t.Errorf("accepted invalid route %+v", r)
		}
	}
}

func TestRejectUnsafeState(t *testing.T) {
	parent := t.TempDir()
	private := filepath.Join(parent, "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(private, link); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"relative", link, link + "/"} {
		if f, err := LockState(dir); err == nil {
			f.Close()
			t.Errorf("allowed %s", dir)
		}
	}
	if err := os.Chmod(private, 0755); err != nil {
		t.Fatal(err)
	}
	if f, err := LockState(private); err == nil {
		f.Close()
		t.Fatal("allowed shared state")
	}
}

func TestRevokedCoreStaysRevoked(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	core, err := identity.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "state")
	route := Route{"websocket", "127.0.0.1:0"}
	if _, err := Initialize(ctx, dir, core.Peer().PublicKey, route); err != nil {
		t.Fatal(err)
	}
	local, err := identity.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := local.RevokeClient(ctx, core.Peer().ID); err != nil {
		t.Fatal(err)
	}
	if _, err := Initialize(ctx, dir, core.Peer().PublicKey, route); err == nil {
		t.Fatal("reinstall restored revoked trust")
	}
	if err := Run(ctx, dir, io.Discard); err == nil || ctx.Err() != nil {
		t.Fatalf("started without grant: %v", err)
	}
}

func TestInvalidConfigurationFailsClosed(t *testing.T) {
	for i, contents := range []string{"", "{}", "bad json"} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, configName), []byte(contents), 0600); err != nil {
				t.Fatal(err)
			}
			if err := Run(t.Context(), dir, io.Discard); err == nil {
				t.Fatal("started without valid config")
			}
		})
	}
}

func TestOneCoreOneIdentity(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	core, err := identity.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	other, err := identity.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "state")
	route := Route{"websocket", "127.0.0.1:0"}
	init := func() (Registration, error) { return Initialize(ctx, dir, core.Peer().PublicKey, route) }
	reg, err := init()
	if err != nil {
		t.Fatal(err)
	}
	local, err := identity.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reg.ID != local.Peer().MachineID() || !reg.PublicKey.Equal(local.Peer().PublicKey) {
		t.Fatal("wrong registration")
	}
	if _, err := Initialize(ctx, dir, other.Peer().PublicKey, route); err == nil {
		t.Fatal("Core takeover allowed")
	}
	refuse := func() {
		t.Helper()
		if _, err := init(); err == nil {
			t.Fatal("reinstall allowed")
		}
		if err := Run(ctx, dir, io.Discard); err == nil || ctx.Err() != nil {
			t.Fatal("startup allowed")
		}
	}
	lock, err := LockState(dir)
	if err != nil {
		t.Fatal(err)
	}
	refuse()
	lock.Close()
	c, err := load(dir)
	if err != nil {
		t.Fatal(err)
	}
	wrong := c
	wrong.Host = other.Peer().ID
	if err := save(dir, wrong); err != nil {
		t.Fatal(err)
	}
	refuse()
	if err := save(dir, c); err != nil {
		t.Fatal(err)
	}
	reinstalled, err := init()
	if err != nil || reinstalled.ID != reg.ID {
		t.Fatalf("reinstall lost registration: %v", err)
	}
	if err := local.TrustClient(ctx, other.Peer(), "other"); err != nil {
		t.Fatal(err)
	}
	refuse()
}
