package machines

import (
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
)

func TestRemoveProjectSandbox(t *testing.T) {
	ctx := t.Context()
	db := storetest.Open(t, events.Schema, Schema)
	s := New(db, events.New(), nil)
	// Startup restores the sandbox's power lease. Neither a missing Host
	// installer nor an unconfirmed remote delete should hold up the project.
	s.boat = &sandbox{t: t}
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO machines(id,host,token,environment,project,command_holds) VALUES
		 ('sandbox','a','token','box','project',1), ('computer','b',NULL,NULL,'project',0)`)
		return err
	}))
	check(t, s.Start(ctx, Handlers{Interrupt: s.ReleaseCommand}))
	defer s.Close()
	for _, tc := range [][2]string{{"computer", "project"}, {"sandbox", "another"}} {
		if err := db.Write(ctx, func(tx *store.Tx) error { return s.RemoveSandbox(tx, id.Machine(tc[0]), id.Project(tc[1])) }); !errors.Is(err, problem.Conflict) {
			t.Fatalf("unsafe removal of %v: %v", tc, err)
		}
	}
	remove := func(tx *store.Tx) error {
		if err := s.RemoveSandbox(tx, "sandbox", "project"); err != nil {
			return err
		}
		_, err := BorrowedManager(tx, "project", "computer")
		return err
	}
	abort := errors.New("abort")
	if err := db.Write(ctx, func(tx *store.Tx) error {
		if err := remove(tx); err != nil {
			return err
		}
		return abort
	}); !errors.Is(err, abort) {
		t.Fatal(err)
	}
	if !s.busy("sandbox") {
		t.Fatal("rollback lost the command lease")
	}
	check(t, db.Write(ctx, remove))
	r, err := s.read(ctx, "sandbox")
	check(t, err)
	if r.State != Removing || r.holds != 0 || s.busy("sandbox") {
		t.Fatal("command or lease survived a committed deletion")
	}
	stale := Lease{id: "sandbox", generation: r.generation - 1}
	if err := db.Write(ctx, stale.HoldCommand); !errors.Is(err, problem.Conflict) {
		t.Fatal("stale lease started a command", err)
	}
}
