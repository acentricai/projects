package machines

import (
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/linktest"
)

type registry struct{ m link.Machine }

func (r registry) Machine(id.Host) (link.Machine, error) { return r.m, nil }

func TestRemoval(t *testing.T) {
	db := storetest.Open(t, events.Schema, Schema)
	s := New(db, events.New(), registry{&linktest.Machine{}})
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
