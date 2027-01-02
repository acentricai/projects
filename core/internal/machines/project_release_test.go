package machines

import (
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
)

func TestRemoveProjectSandbox(t *testing.T) {
	ctx := t.Context()
	db := storetest.Open(t, events.Schema, places.Schema, Schema)
	s := New(db, events.New(), nil, placestest.Config())
	// Startup restores the sandbox's power lease. Neither a missing Host
	// installer nor an unconfirmed remote delete should hold up the project.
	place := s.usePlace(t, newSandbox(t))
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO machines(id,host,token,environment,project,hostname,command_holds,place) VALUES
		 ('sandbox','a','token','box','project','one',1,?), ('computer','b',NULL,NULL,'project','two',0,?)`, place, place)
		return err
	}))
	check(t, s.Start(ctx, Handlers{Interrupt: func(tx *store.Tx, m id.Machine, next State) error {
		if next != Removing {
			t.Error("command retired as a restart during deletion")
		}
		return s.ReleaseCommand(tx, m)
	}}))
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

// A lost allocation response still leases the snapshot. Project deletion
// can commit both cleanup intents, but the place must not lose the snapshot until
// every allocation is accounted for, even on a restart between the two.
func TestRemoveProjectWithLeasedTemplate(t *testing.T) {
	dir := storetest.Dir(t)
	ctx := t.Context()
	b := new(templateProvider)
	open := func() (*Service, templateKey) {
		db, err := store.Open(ctx, dir, events.Schema, places.Schema, Schema)
		check(t, err)
		s, k := templateService(t, db, b)
		s.life = ctx
		s.handlers.Installer = newSandbox(t)
		s.handlers.Template = activeTemplate
		return s, k
	}
	s, k := open()
	v := editDraft(t, s, 1, "update", "echo draft", "edit", nil)
	editDraft(t, s, v.Revision, "build", "", "build", nil)
	check(t, s.runTemplate(ctx, k))
	name := b.last
	var m id.Machine
	check(t, s.db.Write(ctx, func(tx *store.Tx) (err error) {
		m, err = s.Reserve(tx, Spec{Project: sampleProject})
		if err != nil {
			return err
		}
		return s.Provision(tx, m)
	}))
	from := make(chan string, 1)
	s.usePlace(t, watchAllocation{b, from})
	s.resume(m) // fails after persisting the allocation attempt
	r, err := s.read(ctx, m)
	check(t, err)
	if name == "" || r.snapshot != name || r.Problem != "allocation" || len(from) == 0 || <-from != name {
		t.Fatal("allocation did not retain the lease")
	}
	if err := s.db.Write(ctx, func(tx *store.Tx) error { return s.DeleteTemplate(tx, sampleProject) }); !errors.Is(err, problem.Conflict) {
		t.Fatal("clearing allowed before retirement", err)
	}
	check(t, s.db.Write(ctx, func(tx *store.Tx) error {
		if err := s.RemoveSandbox(tx, m, sampleProject); err != nil {
			return err
		}
		return s.DeleteTemplate(tx, sampleProject)
	}))
	blocked := func() {
		t.Helper()
		if err := s.runTemplate(ctx, k); !errors.Is(err, problem.Conflict) || b.snaps[name] != places.Saved {
			t.Fatalf("cleared a leased snapshot: %v", err)
		}
	}
	b.failCleanup = true
	s.resume(m)
	blocked()
	b.failCleanup = false
	// Kill this Core after the place answers, before the Machine checkpoint.
	at, release := faulttest.Block(t, "machines/remove/after-delete")
	defer release()
	done := make(chan struct{})
	go func() { defer close(done); s.resume(m) }()
	select {
	case <-at:
	case <-done:
		t.Fatal("missing remote cleanup")
	}
	check(t, s.db.Close())
	release()
	<-done
	s, k = open()
	defer s.db.Close()
	blocked()
	s.resume(m)
	check(t, s.runTemplate(ctx, k))
	if len(b.snaps) != 0 {
		t.Fatal("cleanup never released the template")
	}
}

func TestDeleteTemplateAcrossPlaces(t *testing.T) {
	ctx := t.Context()
	b := &templateProvider{snaps: map[string]places.Progress{"build-one": places.Saved, "build-two": places.Saved}}
	s, first := templateService(t, storetest.Open(t, events.Schema, places.Schema, Schema), b)
	second := templateKey{sampleProject, id.New[id.Place]()}
	names := map[templateKey]string{first: "build-one", second: "build-two"}
	check(t, s.db.Write(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO places(id,provider,name) VALUES(?,'test','second')`, second.place); err != nil {
			return err
		}
		for k, name := range names {
			if err := s.saveTemplate(tx, k, &templateRecord{Template: Template{Revision: 3, State: "ready"}, Name: name}); err != nil {
				return err
			}
		}
		for k, want := range names {
			name, err := activeTemplate(tx, "new", k.project, k.place)
			if err != nil || name != want {
				t.Errorf("wrong snapshot at %s: %q, %v", k.place, name, err)
			}
		}
		return s.DeleteTemplate(tx, sampleProject)
	}))
	check(t, s.db.Read(ctx, func(tx *store.Tx) error {
		for k := range names {
			r, err := loadTemplate(tx, k)
			if err != nil {
				return err
			}
			if !r.Deleting || r.State != "clearing" || !r.Busy {
				t.Errorf("missed cleanup at %s", k.place)
			}
		}
		return nil
	}))
	check(t, s.runTemplate(ctx, first))
	if len(b.snaps) != 1 || b.snaps[names[second]] != places.Saved {
		t.Fatal("first cleanup disturbed the other place")
	}
	check(t, s.runTemplate(ctx, second))
	if len(b.snaps) != 0 {
		t.Fatal("missed cleanup at second place")
	}
}
