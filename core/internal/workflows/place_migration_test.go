package workflows

import (
	"crypto/rand"
	"errors"
	"io/fs"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
)

// A rollback changes the program, not the database. The old program applies
// only the first two team files and never runs the backfill.
func openPlaceVersion(t *testing.T, dir string, current bool) Places {
	t.Helper()
	schema := team.Schema
	if !current {
		old := fstest.MapFS{}
		for _, name := range []string{"schema/001.sql", "schema/002.sql"} {
			data, err := fs.ReadFile(schema.Files, name)
			check(t, err)
			old[name] = &fstest.MapFile{Data: data}
		}
		schema.Files = old
	}
	db, err := store.Open(t.Context(), dir, events.Schema, accounts.Schema, places.Schema, machines.Schema, schema)
	check(t, err)
	log := events.New()
	r := placestest.Config()
	r.Automatic = &places.Automatic{Provider: "local", Name: "Computer", Service: placestest.NewComputer()}
	s := Places{DB: db, Log: log, Registry: r, Machines: machines.New(db, log, nil, r)}
	check(t, db.Write(t.Context(), func(tx *store.Tx) error {
		if err := r.Bootstrap(tx, ""); err != nil {
			return err
		}
		if current {
			return s.Backfill(tx)
		}
		return nil
	}))
	return s
}

// The Manager uses an enrolled computer. Neither that enrollment nor the
// automatic place is permission to put more members on a computer.
func oldPlaceProject(t *testing.T, s Places) id.Project {
	t.Helper()
	p := id.New[id.Project]()
	check(t, s.DB.Write(t.Context(), func(tx *store.Tx) error {
		a := id.New[id.Account]()
		if _, err := tx.Exec(`INSERT INTO accounts(id,provider,name,created) VALUES(?,'scripted','Test',1)`, a); err != nil {
			return err
		}
		m, err := s.Machines.Attach(tx, id.New[id.Host]())
		if err != nil {
			return err
		}
		if err := s.Machines.Assign(tx, m, p); err != nil {
			return err
		}
		_, err = team.New(s.Log).CreateProject(tx, team.NewProject{
			ID: p, Name: "Before", Manager: team.NewMember{Machine: m, Choice: accounts.Choice{Account: a, Model: "m"}},
		})
		return err
	}))
	return p
}

func expectMemberPlaces(t *testing.T, s Places, p id.Project, set bool, want ...id.Place) {
	t.Helper()
	check(t, s.DB.Read(t.Context(), func(tx *store.Tx) error {
		got, explicit, err := team.MemberPlaces(tx, p)
		if explicit != set || !slices.Equal(got, want) {
			t.Errorf("project %s: places %v, set=%t; want %v, set=%t", p, got, explicit, want, set)
		}
		return err
	}))
}

func TestPlaceMigrationRollback(t *testing.T) {
	ctx, dir := t.Context(), storetest.Dir(t)
	old := openPlaceVersion(t, dir, false)
	p := oldPlaceProject(t, old)
	// The previous release connects accounts without knowing project grants.
	connect := func(name string) id.Place {
		t.Helper()
		key := rand.Text()
		change, err := old.Registry.Prepare(ctx, places.Connection{Entry: places.Entry{Provider: old.Registry.Provider}}, &name, &key)
		check(t, err)
		var entry places.Entry
		check(t, old.DB.Write(ctx, func(tx *store.Tx) (err error) { entry, err = old.Registry.Apply(tx, change); return err }))
		return entry.ID
	}
	first := connect("First")
	connect("Second")
	check(t, old.DB.Close())

	current := openPlaceVersion(t, dir, true)
	expectMemberPlaces(t, current, p, true, first)
	check(t, current.DB.Write(ctx, func(tx *store.Tx) error {
		_, changed, err := team.New(current.Log).EditProject(tx, p, 1, team.ProjectEdit{Places: &[]id.Place{}})
		if !changed {
			t.Error("could not clear the grant")
		}
		return err
	}))
	check(t, current.DB.Close())

	old = openPlaceVersion(t, dir, false)
	q := oldPlaceProject(t, old)
	check(t, old.DB.Close())
	current = openPlaceVersion(t, dir, true)
	expectMemberPlaces(t, current, p, true)
	expectMemberPlaces(t, current, q, true, first)
	check(t, current.DB.Close())

	// The old release can remove an unused account. The grant must go with
	// it; upgrading again must not switch the project to the other account.
	old = openPlaceVersion(t, dir, false)
	check(t, old.DB.Write(ctx, func(tx *store.Tx) error { return old.Registry.Remove(tx, first) }))
	check(t, old.DB.Close())
	current = openPlaceVersion(t, dir, true)
	defer current.DB.Close()
	expectMemberPlaces(t, current, q, true)
}

func TestPlaceMigrationFirstConnection(t *testing.T) {
	ctx, dir := t.Context(), storetest.Dir(t)
	old := openPlaceVersion(t, dir, false)
	p := oldPlaceProject(t, old)
	check(t, old.DB.Close())
	s := openPlaceVersion(t, dir, true)
	defer s.DB.Close()
	expectMemberPlaces(t, s, p, false)

	// A failure writing the grant must roll back the connection and receipt.
	check(t, s.DB.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TRIGGER reject_grant BEFORE INSERT ON project_places BEGIN SELECT RAISE(ABORT,'grant failed'); END;`)
		return err
	}))
	req := store.Request{Actor: "owner", Operation: "places/connect", Key: rand.Text()}
	key := rand.Text()
	connect := func() (Place, error) { return s.Connect(ctx, req, s.Registry.Provider, "First", key) }
	if _, err := connect(); err == nil {
		t.Fatal("connection succeeded without its grant")
	}
	check(t, s.DB.Write(ctx, func(tx *store.Tx) error {
		_, err := s.Registry.First(tx)
		if !errors.Is(err, problem.NotFound) {
			t.Errorf("connection survived failed grant: %v", err)
		}
		_, err = tx.Exec(`DROP TRIGGER reject_grant`)
		return err
	}))
	expectMemberPlaces(t, s, p, false)
	first, err := connect()
	check(t, err)
	expectMemberPlaces(t, s, p, true, first.ID)
}
