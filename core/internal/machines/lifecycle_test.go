package machines

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines/boat"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/linktest"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type sandbox struct {
	provider
	SetupRunner
	t                                  *testing.T
	token, key                         string
	start                              time.Time
	snapshots, releases, notifications int
	deleted, revoked                   bool
}

func (b *sandbox) Allocate(ctx context.Context, token string, o boat.Options, start time.Time) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if o.Size != "small" || o.From != "snapshot" || token == "" || start.IsZero() {
		b.t.Error("wrong allocation inputs")
	}
	if b.token != "" && (b.token != token || b.start != start) {
		b.t.Error("new allocation intent")
	}
	b.token, b.start = token, start
	return "environment", nil
}
func (b *sandbox) Installer(context.Context, string, string) (string, func(context.Context, string, []byte) ([]byte, error), error) {
	return "wss://private", nil, nil
}
func (b *sandbox) Maintain(context.Context, string, string, bool, int) error { return nil }
func (b *sandbox) Delete(_ context.Context, env, token string, start time.Time) error {
	if env != "environment" || token != b.token || start != b.start || !b.revoked {
		b.t.Error("unsafe deletion")
	}
	b.deleted = true
	return nil
}
func (b *sandbox) Release(v string) (string, error) {
	if v != "" && v != "v1.0.0" {
		b.t.Error("wrong version")
	}
	return "v1.0.0", nil
}
func (b *sandbox) InstallBound(_ context.Context, _ hosts.Run, s hosts.Spec, bind func(hosts.Registration) error) (hosts.Status, error) {
	if s.Version != "v1.0.0" || s.Endpoint != "wss://private" || s.Validate() != nil {
		b.t.Error("bad installer settings")
	}
	return hosts.Status{}, bind(hosts.Registration{ID: "pinned"})
}
func (b *sandbox) Probe(context.Context, id.Host) error { return nil }
func (b *sandbox) Revoke(_ context.Context, h id.Host) error {
	if h != "pinned" {
		b.t.Error("wrong Host revoked")
	}
	b.revoked = true
	return nil
}
func (b *sandbox) RunSetup(_ context.Context, _ id.Machine, key, script string, d time.Duration) (link.Command, error) {
	if key == "" || b.key != "" && b.key != key || script != standardTools+"saved" || d != 30*time.Minute {
		b.t.Error("setup drifted on recovery")
	}
	b.key = key
	return link.Command{State: link.Exited, Result: &link.CommandResult{ExitCode: new(int)}}, nil
}
func (b *sandbox) handlers() Handlers {
	return Handlers{Commands: b, Installer: b,
		Template:        func(*store.Tx, id.Machine, id.Project) (string, error) { b.snapshots++; return "snapshot", nil },
		ReleaseTemplate: func(*store.Tx, id.Machine) error { b.releases++; return nil },
		Finished:        func(*store.Tx, id.Machine) error { b.notifications++; return nil },
	}
}

func TestManagedRecovery(t *testing.T) {
	for _, point := range []string{"allocate/before-create", "allocate/after-create", "install/before-power", "install/before-trust", "install/after-trust", "setup/before-start", "settle/before-commit", "remove/after-delete"} {
		t.Run(point, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			dir := storetest.Dir(t)
			b := &sandbox{t: t}
			var m id.Machine
			open := func() (*Service, func()) {
				db, err := store.Open(ctx, dir, events.Schema, hosts.Schema, Schema)
				check(t, err)
				s := New(db, events.New(), registry{&linktest.Machine{}})
				s.boat = b
				check(t, s.Start(ctx, b.handlers()))
				return s, func() { s.Close(); check(t, db.Close()) }
			}
			s, closeCore := open()
			at, release := faulttest.Block(t, "machines/"+point)
			defer release()
			check(t, s.db.Write(ctx, func(tx *store.Tx) error {
				var err error
				m, err = s.Reserve(tx, Spec{Project: "project", SetupScript: "saved"})
				if err != nil {
					return err
				}
				return s.Provision(tx, m)
			}))
			remove := func(tx *store.Tx) error { return s.Remove(tx, m) }
			deleting := strings.HasPrefix(point, "remove/")
			if deleting {
				check(t, s.WaitReady(ctx, m))
				check(t, s.db.Write(ctx, remove))
			}
			select {
			case <-at:
			case <-ctx.Done():
				t.Fatal("point not reached")
			}
			if !deleting {
				if err := s.db.Write(ctx, remove); !errors.Is(err, problem.Conflict) {
					t.Fatal("removed while active", err)
				}
			}
			s.cancel()
			release()
			closeCore()
			s, closeCore = open()
			defer closeCore()
			if !deleting {
				check(t, s.WaitReady(ctx, m))
				r, err := s.read(ctx, m)
				check(t, err)
				if r.Environment != "environment" || r.script != "" || r.Setup.Attempt != 1 || r.Host != "pinned" {
					t.Fatal("incomplete recovery")
				}
				check(t, s.db.Write(ctx, remove))
			}
			for {
				next := s.log.Next()
				_, err := s.read(ctx, m)
				if errors.Is(err, problem.NotFound) {
					break
				}
				check(t, err)
				select {
				case <-next:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			if !b.deleted || b.notifications != 1 || b.snapshots != 1 || b.releases != 1 {
				t.Fatal("cleanup, template or settlement not exactly once")
			}
		})
	}
}

func TestMissingReleaseAndUntouchedReservation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db := storetest.Open(t, events.Schema, Schema)
	s := New(db, events.New(), nil)
	s.boat = nil // any allocation would fail the test
	var m, other id.Machine
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		var err error
		other, err = s.Reserve(tx, Spec{})
		if err != nil {
			return err
		}
		m, err = s.Reserve(tx, Spec{})
		if err != nil {
			return err
		}
		return s.Provision(tx, m)
	}))
	check(t, s.Start(ctx, Handlers{Installer: Deployment{&hosts.Deployer{Dir: t.TempDir()}}}))
	defer s.Close()
	if err := s.WaitReady(ctx, m); !errors.Is(err, problem.Unavailable) {
		t.Fatal(err)
	}
	st, err := s.Status(ctx, m)
	check(t, err)
	if st.Problem != "release" || st.Environment != "" {
		t.Fatal(st)
	}
	st, err = s.Status(ctx, other)
	check(t, err)
	if st.State != Reserved {
		t.Fatal(st)
	}
}

func TestSetupValidation(t *testing.T) {
	for _, q := range []Spec{{SetupScript: "x\x00"}, {SetupScript: strings.Repeat("a", 1<<20+1)}, {SetupTimeoutMS: -1}, {SetupTimeoutMS: 1 << 62}} {
		if !errors.Is(validateSetup(q.SetupScript, q.SetupTimeoutMS), problem.Invalid) {
			t.Error("accepted bad setup")
		}
	}
	check(t, validateSetup(strings.Repeat("a", 1<<20), 0))
}

type lostObservation struct {
	*sandbox
	service  *Service
	firstKey string
}

func (r *lostObservation) RunSetup(ctx context.Context, m id.Machine, key, script string, d time.Duration) (link.Command, error) {
	if r.firstKey == "" {
		r.firstKey = key
		err := r.service.db.Write(ctx, func(tx *store.Tx) error { return r.service.BindSetup(tx, m, key, "cmd-claimed") })
		if err != nil {
			r.t.Error(err)
		}
		return link.Command{}, link.ErrUnavailable
	}
	if key != r.firstKey {
		r.t.Error("opened a new attempt on a lost reply")
	}
	return r.sandbox.RunSetup(ctx, m, key, script, d)
}

func TestSetupObservationErrorIsNotAFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	db := storetest.Open(t, events.Schema, hosts.Schema, Schema)
	b := &sandbox{t: t}
	s := New(db, events.New(), registry{&linktest.Machine{}})
	s.boat = b
	h := b.handlers()
	h.Commands = &lostObservation{sandbox: b, service: s}
	check(t, s.Start(ctx, h))
	defer s.Close()
	var m id.Machine
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		var err error
		m, err = s.Reserve(tx, Spec{Project: "project", SetupScript: "saved"})
		if err != nil {
			return err
		}
		return s.Provision(tx, m)
	}))
	check(t, s.WaitReady(ctx, m))
	st, err := s.Status(ctx, m)
	check(t, err)
	if st.Setup.Attempt != 1 || st.Setup.Command != "cmd-claimed" || st.Setup.State != "succeeded" {
		t.Fatal(st.Setup)
	}
}

type newRelease struct{ *sandbox }

func (b newRelease) Release(v string) (string, error) {
	if v == "v0.9.0" {
		return "", os.ErrNotExist
	}
	return b.sandbox.Release(v)
}
func TestRetryInstallationAfterUpgrade(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	db := storetest.Open(t, events.Schema, hosts.Schema, Schema)
	b := &sandbox{t: t}
	s := New(db, events.New(), registry{&linktest.Machine{}})
	s.boat = b
	h := b.handlers()
	h.Installer = newRelease{b}
	check(t, s.Start(ctx, h))
	defer s.Close()
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO machines(id,token,state,problem,started,version,environment,script) VALUES('m','original','provisioning','installation',1,'v0.9.0','existing','saved')`)
		if err != nil {
			return err
		}
		return s.Provision(tx, "m")
	}))
	check(t, s.WaitReady(ctx, "m"))
	r, err := s.read(ctx, "m")
	check(t, err)
	if r.Environment != "existing" || r.Version != "v1.0.0" || r.token != "original" || r.Setup.Attempt != 1 || b.token != "" {
		t.Fatal("retry lost the allocation or release")
	}
}
