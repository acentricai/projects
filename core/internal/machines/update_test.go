package machines

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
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

// The channel to the place is independent of the pinned Host's connection.
type upgrade struct {
	*sandbox
	places.Restarter
	linktest.Machine
	current                   atomic.Value
	installed, starts, checks atomic.Int32
	asleep, terminal, fail    bool
}

type upgradeHosts struct{ u *upgrade }

func (h upgradeHosts) Machine(id.Host) (link.Machine, error) { return h.u, nil }
func (h upgradeHosts) Status(id.Host) (hosts.Status, error) {
	return h.u.current.Load().(hosts.Status), nil
}
func (h upgradeHosts) Ready(id.Host) (int64, bool) { return 1, h.u.current.Load().(hosts.Status).Ready }
func (u *upgrade) ListTerminals(context.Context) ([]link.TerminalInfo, error) {
	if u.terminal {
		return []link.TerminalInfo{{ID: "detached"}}, nil
	}
	return nil, nil
}
func (u *upgrade) Release(string) (string, error) { return "v1.1.0", nil }
func (u *upgrade) KeepAwake(_ context.Context, _ places.Ref, _ time.Duration, active bool) error {
	if active {
		u.starts.Add(1)
		if u.asleep && u.installed.Load() == 0 {
			u.current.Store(hosts.Status{Problem: hosts.Outdated})
		}
	}
	return nil
}
func (u *upgrade) State(context.Context, places.Ref) (places.State, error) {
	u.checks.Add(1)
	if u.asleep && u.starts.Load() == 0 {
		return places.Asleep, nil
	}
	return places.Awake, nil
}
func (u *upgrade) Install(ctx context.Context, r places.Ref, p places.Program) error {
	if p.Version != "v1.1.0" || r.ID != "box" || r.Key != "token" {
		u.t.Error("unexpected install")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	u.installed.Add(1)
	return u.sandbox.Install(ctx, r, p)
}
func (u *upgrade) Accept(_ context.Context, h hosts.Registration, version string) error {
	u.checkRegistration(h)
	if version != "v1.1.0" {
		u.t.Error("unexpected update version")
	}
	if u.fail {
		return errors.New("private installer failure")
	}
	u.current.Store(hosts.Status{Ready: true, Online: true, Version: version})
	return nil
}
func updateFixture(t *testing.T) (*Service, *upgrade) {
	u := &upgrade{sandbox: newSandbox(t)}
	u.current.Store(hosts.Status{Online: true, Ready: true, Version: "v1.0.0"})
	db := storetest.Open(t, events.Schema, places.Schema, Schema)
	s := New(db, events.New(), upgradeHosts{u}, placestest.Config())
	place := s.usePlace(t, u)
	s.handlers.Installer, s.bundled, s.life = u, "v1.1.0", t.Context()
	check(t, db.Write(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO machines(place,id,host,token,environment,version) VALUES(?,'m',?,'token','box','v1.0.0')`, place, u.hostID())
		return err
	}))
	return s, u
}

func TestUpdateRefusesDifferentHost(t *testing.T) {
	s, u := updateFixture(t)
	original := u.hostID()
	u.sandbox = newSandbox(t)
	s.update("m")
	r, err := s.read(t.Context(), "m")
	check(t, err)
	if u.installed.Load() != 1 || r.updateIssue != "installation" {
		t.Fatal("expected the install to fail")
	}
	if r.Host != original || r.Version != "v1.0.0" || u.current.Load().(hosts.Status).Version != r.Version {
		t.Fatal("update did not reject a change of Host key")
	}
}

func TestUpdateQuiet(t *testing.T) {
	for _, tc := range []string{"lease", "command", "terminal", "sleeping", "newer", "unknown"} {
		t.Run(tc, func(t *testing.T) {
			s, u := updateFixture(t)
			switch tc {
			case "lease":
				s.leases["m"] = 1
			case "command":
				s.leases["m"] = 1
				check(t, s.db.Write(t.Context(), func(tx *store.Tx) error { _, err := tx.Exec(`UPDATE machines SET command_holds=1`); return err }))
			case "terminal":
				u.terminal = true
			case "sleeping":
				u.asleep = true
			case "newer":
				u.current.Store(hosts.Status{Ready: true, Online: true, Version: "v2.0.0"})
			case "unknown":
				u.current.Store(hosts.Status{Ready: true, Online: true, Version: "dev"})
			}
			s.update("m")
			if u.starts.Load() != 0 || u.installed.Load() != 0 || tc != "sleeping" && u.checks.Load() != 0 {
				t.Fatal("busy, sleeping or newer Host touched")
			}
		})
	}
}
func TestUpgradeBeforeFirstLease(t *testing.T) {
	s, u := updateFixture(t)
	u.asleep, u.terminal = true, true
	u.current.Store(hosts.Status{})
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	check(t, s.Start(ctx, Handlers{Installer: u}))
	defer s.Close()
	l, err := s.Acquire(ctx, "m")
	check(t, err)
	defer l.Release()
	if !l.Ready() || u.installed.Load() != 1 || u.Starts() != 0 {
		t.Fatal("lease before update or dispatch during update")
	}
}
func TestUpgradeRetry(t *testing.T) {
	s, u := updateFixture(t)
	u.fail = true
	var previous int64
	for i := 1; i <= maxUpdates; i++ {
		check(t, s.db.Write(t.Context(), func(tx *store.Tx) error { _, err := tx.Exec(`UPDATE machines SET update_after=0`); return err }))
		s.update("m")
		s.update("m")
		r, err := s.read(t.Context(), "m")
		check(t, err)
		if r.updating || r.updateAttempts != i || r.updateAfter <= previous || u.installed.Load() != int32(i) {
			t.Fatal("retry gate failed")
		}
		previous = r.updateAfter
	}
	check(t, s.db.Write(t.Context(), func(tx *store.Tx) error { _, err := tx.Exec(`UPDATE machines SET update_after=0`); return err }))
	s.update("m")
	if u.installed.Load() != int32(maxUpdates) {
		t.Fatal("retry limit")
	}
	l, err := s.Acquire(t.Context(), "m")
	check(t, err)
	l.Release()
	s.workers.Wait()
	check(t, s.db.Write(t.Context(), func(tx *store.Tx) error {
		h, err := s.Health(tx, "m")
		if err != nil {
			return err
		}
		if h.State != "update_needed" || !h.Restartable {
			t.Error(h)
		}
		return s.Restart(tx, "m", "manual")
	}))
	r, err := s.read(t.Context(), "m")
	check(t, err)
	if r.updateAttempts != 0 {
		t.Fatal("manual restart did not reset retries")
	}
}
func TestUpdateRecovery(t *testing.T) {
	for _, point := range []string{"claimed", "before-install", "installed"} {
		t.Run(point, func(t *testing.T) {
			s, u := updateFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			at, release := faulttest.Block(t, "machines/update/"+point)
			defer release()
			check(t, s.Start(ctx, Handlers{Installer: u}))
			select {
			case <-at:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if _, err := s.tryAcquire(ctx, "m", "", ordinary); !errors.Is(err, errUpdating) {
				t.Fatal("lease not fenced", err)
			}
			if err := s.db.Write(ctx, func(tx *store.Tx) error { return s.Restart(tx, "m", "restart") }); !errors.Is(err, problem.Conflict) {
				t.Fatal("restart not fenced", err)
			}
			if err := s.db.Write(ctx, func(tx *store.Tx) error { return s.Remove(tx, "m") }); !errors.Is(err, problem.Conflict) {
				t.Fatal("remove not fenced", err)
			}
			s.cancel()
			release()
			s.Close()
			if point == "before-install" {
				// A previously stopped service cannot supply another heartbeat.
				u.current.Store(hosts.Status{Problem: "connection"})
			}
			recovered := New(s.db, events.New(), s.hosts, placestest.Config())
			recovered.usePlace(t, u)
			check(t, recovered.Start(ctx, Handlers{Installer: u}))
			defer recovered.Close()
			l, err := recovered.Acquire(ctx, "m")
			check(t, err)
			defer l.Release()
			r, err := recovered.read(ctx, "m")
			check(t, err)
			if r.Version != "v1.1.0" || r.updating || r.Host != u.hostID() {
				t.Fatal("bad recovery")
			}
		})
	}
}

func TestIncompatibleHostWithSavedCommand(t *testing.T) {
	s, u := updateFixture(t)
	ctx := t.Context()
	u.current.Store(hosts.Status{Problem: hosts.Outdated})
	check(t, s.db.Write(ctx, func(tx *store.Tx) error { _, err := tx.Exec(`UPDATE machines SET command_holds=1`); return err }))
	s.leases["m"] = 1
	s.update("m")
	r, err := s.read(ctx, "m")
	check(t, err)
	if r.Version != "v1.1.0" || r.holds != 1 || !s.busy("m") || u.Starts() != 0 {
		t.Fatal("durable command must still be held, never repeated")
	}
}

type wakingHosts struct{ upgradeHosts }

func (h wakingHosts) RefreshRoute(_ context.Context, host id.Host, endpoint string) error {
	if host != h.u.hostID() || endpoint != "wss://private" || h.u.starts.Load() == 0 {
		return link.ErrInvalid
	}
	h.u.current.Store(hosts.Status{Online: true, Ready: true, Version: "v1.0.0"})
	return nil
}

func TestWakeRefreshesDisconnectedRoute(t *testing.T) {
	s, u := updateFixture(t)
	s.hosts = wakingHosts{upgradeHosts{u}}
	u.current.Store(hosts.Status{Problem: "connection"})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	l, err := s.Acquire(ctx, "m")
	check(t, err)
	l.Release()
	s.workers.Wait()
	if u.installed.Load() != 0 || u.starts.Load() != 1 {
		t.Fatal("expected one wake without any installation")
	}
}

func TestNewReleaseRepairsExhaustedUpdate(t *testing.T) {
	s, u := updateFixture(t)
	check(t, s.db.Write(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE machines SET update_issue='installation',update_target='v1.0.1',update_attempts=?,update_after=?`, maxUpdates, time.Now().Add(time.Hour).UnixMilli())
		return err
	}))
	check(t, s.Start(t.Context(), Handlers{Installer: u}))
	defer s.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	for {
		changed := s.log.Next()
		r, err := s.read(ctx, "m")
		check(t, err)
		if !r.updating && r.Version == "v1.1.0" && r.updateAttempts == 0 && r.updateIssue == "" {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("did not repair automatically")
		case <-changed:
		}
	}
}
