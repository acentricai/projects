package machines

import (
	"crypto/ed25519"
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link/linktest"
)

func TestNetworkAssignment(t *testing.T) {
	ctx := t.Context()
	db := storetest.Open(t, events.Schema, hosts.Schema, Schema)
	enrollment, err := hosts.New(db, storetest.Dir(t))
	check(t, err)
	key, _, err := ed25519.GenerateKey(nil)
	check(t, err)
	s := New(db, events.New(), registry{&linktest.Machine{}})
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
	if err := db.Write(ctx, func(tx *store.Tx) error { _, err := s.JoinNetwork(tx, m, string(project)); return err }); !errors.Is(err, problem.Denied) {
		t.Fatalf("joined another project: %v", err)
	}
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
		if member != m || n.ID != string(project) || n.Hostname == "" {
			t.Error("missing membership")
		}
		target, err := s.ResolveNetwork(tx, n.ID, n.Hostname)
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
	if err := db.Read(ctx, func(tx *store.Tx) error { _, err := s.ResolveNetwork(tx, n.ID, n.Hostname); return err }); !errors.Is(err, problem.Denied) {
		t.Fatal("returned Machine still reachable", err)
	}
}
