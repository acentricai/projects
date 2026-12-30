package hosts

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net"
	"sync"
	"testing"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func fixture(t *testing.T) link.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(nil)
	check(t, err)
	return pub
}
func idle(_ context.Context, _ id.Host, ln net.Listener) error { return ln.Close() }

func service(t *testing.T, dir string, e Endpoints) *Service {
	t.Helper()
	db, err := store.Open(t.Context(), dir, Schema)
	check(t, err)
	t.Cleanup(func() { db.Close() })
	s, err := New(db, dir)
	check(t, err)
	check(t, s.Start(t.Context(), e))
	t.Cleanup(s.Close)
	return s
}

func register(t *testing.T, s *Service, key link.PublicKey, endpoint string) id.Host {
	t.Helper()
	var host id.Host
	check(t, s.db.Write(t.Context(), func(tx *store.Tx) error { var err error; host, err = s.RegisterAt(tx, key, endpoint); return err }))
	check(t, s.sync())
	return host
}

func TestInvalidRegistration(t *testing.T) {
	s := service(t, storetest.Dir(t), Endpoints{Tools: idle})
	for _, ep := range []string{"localhost:123", "ws://public.example", "ws://localhost", "https://public.example", "wss://user@example.org", "wss://host:70000", "wss://host:0", "wss://example.org/#token", "wss://host:"} {
		key := fixture(t)
		err := s.db.Write(t.Context(), func(tx *store.Tx) error { _, err := s.RegisterAt(tx, key, ep); return err })
		if !errors.Is(err, problem.Invalid) {
			t.Errorf("accepted invalid route: %v", err)
		}
	}
	err := s.db.Write(t.Context(), func(tx *store.Tx) error { _, err := s.Register(tx, nil); return err })
	if !errors.Is(err, problem.Invalid) {
		t.Fatal("accepted invalid key")
	}
	if len(s.List()) != 0 {
		t.Fatal("invalid registration changed trust")
	}
}

func TestRegistrationAndRevocation(t *testing.T) {
	ctx := t.Context()
	dir := storetest.Dir(t)
	s := service(t, dir, Endpoints{Tools: idle})
	key := fixture(t)
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			err := s.db.Write(ctx, func(tx *store.Tx) error { _, err := s.Register(tx, key); return err })
			if err != nil {
				t.Error(err)
			}
			_ = s.List()
		})
	}
	wg.Wait()
	check(t, s.sync())
	if len(s.List()) != 1 {
		t.Fatal("duplicate registrations")
	}
	host := s.List()[0].ID
	first, err := s.Machine(host)
	check(t, err)
	register(t, s, key, "")
	same, err := s.Machine(host)
	check(t, err)
	if first != same {
		t.Fatal("duplicate registration interrupted the connection")
	}
	wrong := fixture(t)
	err = s.db.Write(ctx, func(tx *store.Tx) error { return s.ReplaceRoute(tx, host, wrong, "") })
	if !errors.Is(err, problem.Conflict) {
		t.Fatal("accepted changed key")
	}
	check(t, first.StopCommand(ctx, "pending"))
	const url = "wss://127.0.0.1:1/private"
	err = s.db.Write(ctx, func(tx *store.Tx) error { _, err := s.RegisterAt(tx, key, url); return err })
	if !errors.Is(err, problem.Conflict) {
		t.Fatal("install changed a route")
	}
	check(t, s.db.Write(ctx, func(tx *store.Tx) error { return s.ReplaceRoute(tx, host, key, url) }))
	check(t, s.sync())
	if err := first.StopCommand(ctx, "stale"); !errors.Is(err, link.ErrOffline) {
		t.Fatalf("retired handle still usable: %v", err)
	}
	s.Close()
	check(t, s.db.Close())
	s = service(t, dir, Endpoints{Tools: idle})
	if b := s.binding(host); b.reverse || b.machine.Status().PendingStops != 1 {
		t.Fatal("route change lost the queued stop or failed to commit")
	}
	check(t, s.Revoke(ctx, host))
	if _, err := s.Machine(host); !errors.Is(err, problem.NotFound) {
		t.Fatal("revoked handle returned")
	}
	register(t, s, key, "")
	if s.binding(host).machine.Status().PendingStops != 0 {
		t.Fatal("new enrollment inherited a stop")
	}
}

func TestRestoreInterruptedChanges(t *testing.T) {
	dir := storetest.Dir(t)
	s := service(t, dir, Endpoints{Tools: idle})
	key := fixture(t)
	host := register(t, s, key, "")
	// Commit a new route after workers have stopped, as if Core died before wakeup.
	s.Close()
	check(t, s.db.Write(t.Context(), func(tx *store.Tx) error { return s.ReplaceRoute(tx, host, key, "wss://127.0.0.1:1/private") }))
	check(t, s.db.Close())
	s = service(t, dir, Endpoints{Tools: idle})
	if s.binding(host).reverse {
		t.Fatal("interrupted route change lost")
	}
	s.Close()
	check(t, s.db.Write(t.Context(), func(tx *store.Tx) error { _, err := tx.Exec(`DELETE FROM hosts`); return err }))
	check(t, s.db.Close())
	if len(service(t, dir, Endpoints{Tools: idle}).List()) != 0 {
		t.Fatal("revocation left a trusted Host")
	}
}

func TestRestoreRefusesMissingTrust(t *testing.T) {
	dir := storetest.Dir(t)
	s := service(t, dir, Endpoints{Tools: idle})
	host := register(t, s, fixture(t), "")
	s.Close()
	other := fixture(t)
	check(t, s.db.Write(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE hosts SET public_key=? WHERE id=?`, other, host)
		return err
	}))
	reopened, err := New(s.db, dir)
	check(t, err)
	if err := reopened.Start(t.Context(), Endpoints{Tools: idle}); err == nil {
		reopened.Close()
		t.Fatal("route silently restored a changed pin")
	}
}
