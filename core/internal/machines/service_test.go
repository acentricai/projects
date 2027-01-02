package machines

import (
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/linktest"
)

type registry struct{ m link.Machine }

func (r registry) Ready(id.Host) (int64, bool)           { return 1, true }
func (r registry) Machine(id.Host) (link.Machine, error) { return r.m, nil }

func TestRemoval(t *testing.T) {
	db := storetest.Open(t, events.Schema, places.Schema, Schema)
	s := New(db, events.New(), registry{&linktest.Machine{}}, placestest.Config())
	ctx := t.Context()
	var m id.Machine
	if err := db.Write(ctx, func(tx *store.Tx) error {
		var err error
		m, err = s.Attach(tx, "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	remove := func(tx *store.Tx) error { return s.Remove(tx, m) }
	lease, err := s.Acquire(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Write(ctx, remove); !errors.Is(err, problem.Conflict) {
		t.Fatal(err)
	}
	if err := db.Write(ctx, lease.HoldCommand); err != nil {
		t.Fatal(err)
	}
	lease.Release()
	if err := db.Write(ctx, remove); !errors.Is(err, problem.Conflict) {
		t.Fatal(err)
	}
	if err := db.Write(ctx, func(tx *store.Tx) error {
		if err := s.ReleaseCommand(tx, m); err != nil {
			return err
		}
		return remove(tx)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Acquire(ctx, m); !errors.Is(err, problem.NotFound) {
		t.Fatal(err)
	}
	if err := db.Write(ctx, lease.HoldCommand); !errors.Is(err, problem.Conflict) {
		t.Fatal(err)
	}
}

type startingHost struct {
	registry
	ready bool
}

func (h *startingHost) Ready(id.Host) (int64, bool) { return 1, h.ready }

func TestOnlineBeforeToolsReady(t *testing.T) {
	db := storetest.Open(t, events.Schema, places.Schema, Schema)
	host := &startingHost{registry: registry{&linktest.Machine{}}}
	s := New(db, events.New(), host, placestest.Config())
	ctx := t.Context()
	var m id.Machine
	if err := db.Write(ctx, func(tx *store.Tx) error { var err error; m, err = s.Attach(tx, "h"); return err }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Acquire(ctx, m); !errors.Is(err, link.ErrOffline) {
		t.Fatalf("granted lease without tools: %v", err)
	}
	host.ready = true
	l, err := s.Acquire(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	host.ready = false
	if l.Ready() {
		t.Fatal("kept stale readiness across reconnect")
	}
	l.Release()
	if err := db.Write(ctx, func(tx *store.Tx) error { return s.Remove(tx, m) }); err != nil {
		t.Fatal("failed acquisition leaked a lease", err)
	}
}
