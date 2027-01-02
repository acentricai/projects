package machines

import (
	"crypto/ed25519"
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link/linktest"
)

func TestNetworkAssignment(t *testing.T) {
	ctx := t.Context()
	db := storetest.Open(t, events.Schema, hosts.Schema, places.Schema, Schema)
	enrollment, err := hosts.New(db, storetest.Dir(t))
	check(t, err)
	key, _, err := ed25519.GenerateKey(nil)
	check(t, err)
	s := New(db, events.New(), registry{&linktest.Machine{}}, placestest.Config())
	var m id.Machine
	var host id.Host
	project := id.New[id.Project]()
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		var err error
		host, err = enrollment.Register(tx, key)
		if err != nil {
			return err
		}
		m, err = s.Attach(tx, host)
		return err
	}))
	var n Network
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		if err := s.Assign(tx, m, project); err != nil {
			return err
		}
		member, src, err := s.NetworkSource(tx, host)
		if err != nil {
			return err
		}
		n = src
		if member != m || n.Project != project || n.Hostname == "" {
			t.Error("missing membership")
		}
		target, err := s.ResolveNetwork(tx, n.Project, n.Hostname)
		if target != m {
			t.Error("wrong target")
		}
		return err
	}))
	lease, err := s.AcquireNetworkSource(ctx, m)
	check(t, err)
	unassign := func(tx *store.Tx) error { return s.Unassign(tx, m, project) }
	if err := db.Write(ctx, unassign); !errors.Is(err, problem.Busy) {
		t.Fatal("released active endpoint", err)
	}
	lease.Release()
	check(t, db.Write(ctx, unassign))
	if err := db.Read(ctx, func(tx *store.Tx) error { _, err := s.ResolveNetwork(tx, n.Project, n.Hostname); return err }); !errors.Is(err, problem.Denied) {
		t.Fatal("returned Machine still reachable", err)
	}
}

func TestPersonalDisconnectAndAssignment(t *testing.T) {
	ctx := t.Context()
	db := storetest.Open(t, events.Schema, places.Schema, Schema)
	s := New(db, events.New(), nil, placestest.Config())
	var managed, personal id.Machine
	project := id.New[id.Project]()
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		var err error
		managed, err = s.Reserve(tx, Spec{})
		if err != nil {
			return err
		}
		personal, err = s.Attach(tx, "personal")
		if err != nil {
			return err
		}
		return s.Assign(tx, personal, project)
	}))
	check(t, db.Read(ctx, func(tx *store.Tx) error {
		all, err := s.PersonalComputers(tx)
		if err != nil {
			return err
		}
		if len(all) != 1 || all[0].Project != project || all[0].ID != personal {
			t.Error("wrong personal list", all)
		}
		return nil
	}))
	for m, want := range map[id.Machine]error{personal: problem.Conflict, managed: problem.Conflict, id.New[id.Machine](): problem.NotFound} {
		if err := db.Write(ctx, func(tx *store.Tx) error { _, err := s.RemovePersonal(tx, m); return err }); !errors.Is(err, want) {
			t.Fatal(err)
		}
	}
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		if err := s.Unassign(tx, personal, project); err != nil {
			return err
		}
		h, err := s.RemovePersonal(tx, personal)
		if err != nil {
			return err
		}
		_, err = s.Attach(tx, h)
		return err
	}))
}
