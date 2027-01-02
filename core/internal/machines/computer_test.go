package machines

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/linktest"
)

// No Core release directory is available. The only program we can accept
// is the one the place runs. Any request for a release fails the test.
type folderHost struct {
	Installer
	SetupRunner
	accepted, revoked id.Host
	version, script   string
}

func (h *folderHost) Accept(_ context.Context, reg hosts.Registration, version string) error {
	h.accepted, h.version = reg.ID, version
	return nil
}
func (h *folderHost) Revoke(_ context.Context, host id.Host) error {
	h.revoked = host
	return nil
}
func (h *folderHost) RunSetup(_ context.Context, _ id.Machine, _, script string, _ time.Duration) (link.Command, error) {
	h.script += script
	return link.Command{State: link.Exited, Result: &link.CommandResult{ExitCode: new(int)}}, nil
}

// Run the lifecycle worker one pass at a time so the test can take the
// computer offline between allocation attempts without a scheduler race.
func folderService(t *testing.T, db *store.DB, c *placestest.Computer, h *folderHost) (*Service, id.Place) {
	t.Helper()
	config := placestest.Config()
	config.Automatic = &places.Automatic{Provider: "local", Name: "Computer", Service: c}
	var place id.Place
	check(t, db.Write(t.Context(), func(tx *store.Tx) error {
		if err := config.Bootstrap(tx, ""); err != nil {
			return err
		}
		ids, err := config.All(tx)
		if err != nil {
			return err
		}
		if len(ids) != 1 {
			return problem.Conflict
		}
		place = ids[0]
		return nil
	}))
	live := &versionRegistry{registry: registry{&linktest.Machine{}}, status: hosts.Status{Ready: true, Online: true, Version: "v0.0.9"}}
	s := New(db, events.New(), live, config)
	s.life, s.bundled = t.Context(), "v2.0.0"
	s.handlers = Handlers{Installer: h, Commands: h, Template: func(*store.Tx, id.Machine, id.Project, id.Place) (string, error) {
		t.Error("asked for a template for an existing folder")
		return "", problem.Invalid
	}}
	return s, place
}

func TestComputerFolder(t *testing.T) {
	for _, tc := range []struct{ name, folder, script string }{
		{"relative", "project/work", "echo setup"},
		{"absolute", "/project/work", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			db := storetest.Open(t, events.Schema, hosts.Schema, places.Schema, Schema)
			c, h := placestest.NewComputer(), new(folderHost)
			s, p := folderService(t, db, c, h)
			var m id.Machine
			check(t, db.Write(ctx, func(tx *store.Tx) (err error) {
				m, err = s.Reserve(tx, Spec{Project: "project", Place: p, Folder: tc.folder, SetupScript: tc.script})
				if err != nil {
					return err
				}
				return s.Provision(tx, m)
			}))
			view := func(state string) {
				t.Helper()
				check(t, db.Read(ctx, func(tx *store.Tx) error {
					status, err := ProvisionStatus(tx, m)
					if err != nil {
						return err
					}
					health, err := s.Health(tx, m)
					if status.Folder != tc.folder || status.Place != p || health.Folder != tc.folder || health.Place != p || health.State != state {
						t.Errorf("wrong folder or state: %+v %+v", status, health)
					}
					return err
				}))
			}
			view("starting")
			s.resume(m)
			s.workers.Wait()
			check(t, s.WaitReady(ctx, m))
			view("ready")
			r, err := s.read(ctx, m)
			check(t, err)
			if r.Place != p || r.Folder != tc.folder || r.Host == "" || r.Host != h.accepted {
				t.Fatal("incorrect Machine binding")
			}
			if r.Version == "" || h.version != r.Version || c.Running(r.Environment) != r.Version {
				t.Fatal("did not install the place's own program")
			}
			if h.script != tc.script {
				t.Fatal("unexpected setup on the computer")
			}
			// Replaying the same options only works if Create got the actual folder.
			env, err := c.Create(ctx, places.Ref{Key: r.token}, places.Options{Folder: tc.folder})
			check(t, err)
			if env != r.Environment || c.Count() != 1 {
				t.Fatal("wrong allocation")
			}
			s.update(m) // The newer Core bundle must not replace this program.
			if h.version != r.Version {
				t.Fatal("installed the Core bundle")
			}
			c.Sleep(env)
			lease, err := s.Acquire(ctx, m)
			check(t, err)
			lease.Release()
			s.workers.Wait()
			if state, err := c.State(ctx, r.ref()); err != nil || state != places.Awake {
				t.Fatal(state, err)
			}
			check(t, db.Write(ctx, func(tx *store.Tx) error { return s.Restart(tx, m, "restart") }))
			s.resume(m)
			check(t, s.WaitReady(ctx, m))
			check(t, db.Write(ctx, func(tx *store.Tx) error { return s.Remove(tx, m) }))
			s.resume(m)
			if c.Count() != 0 || h.revoked != r.Host {
				t.Fatal("removal lost the binding")
			}
		})
	}
}

func TestComputerRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db := storetest.Open(t, events.Schema, hosts.Schema, places.Schema, Schema)
	c, h := placestest.NewComputer(), new(folderHost)
	s, p := folderService(t, db, c, h)
	c.Cut(true)
	var m id.Machine
	check(t, db.Write(ctx, func(tx *store.Tx) (err error) {
		m, err = s.Reserve(tx, Spec{Place: p, Folder: "relative"})
		return err
	}))
	provision := func(want error) {
		t.Helper()
		check(t, db.Write(ctx, func(tx *store.Tx) error { return s.Provision(tx, m) }))
		s.resume(m)
		s.workers.Wait()
		if err := s.WaitReady(ctx, m); !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
	}
	provision(problem.Offline)
	c.Cut(false)
	c.Lose()
	provision(problem.Unavailable)
	before, err := s.read(ctx, m)
	check(t, err)
	if c.Count() != 1 || before.Environment != "" {
		t.Fatal("expected a lost allocation reply")
	}
	s, _ = folderService(t, db, c, h)
	provision(nil)
	r, err := s.read(ctx, m)
	check(t, err)
	if r.Place != p || r.token != before.token || c.Count() != 1 || r.Environment == "" {
		t.Fatal("allocated twice")
	}
	s.hosts = registry{&linktest.Machine{}} // no previous Host connection
	c.Cut(true)
	if _, err := s.Acquire(ctx, m); !errors.Is(err, problem.Offline) {
		t.Fatalf("wrong wake error: %v", err)
	}
	s.workers.Wait()
	c.Cut(false)
	lease, err := s.Acquire(ctx, m)
	check(t, err)
	lease.Release()
	s.workers.Wait()

	// The saved enrollment can outlive the connection in Core's configuration.
	s.registry.Automatic = nil
	if err := db.Write(ctx, func(tx *store.Tx) error { return s.Restart(tx, m, "restart") }); !errors.Is(err, problem.Offline) {
		t.Fatalf("restart without a connection: %v", err)
	}
}
