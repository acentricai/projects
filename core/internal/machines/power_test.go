package machines

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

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

type controlledPower struct {
	places.Service
	calls  chan bool
	finish chan error
}

func (*controlledPower) State(context.Context, places.Ref) (places.State, error) {
	return places.Awake, nil
}

func (p *controlledPower) KeepAwake(ctx context.Context, r places.Ref, d time.Duration, active bool) error {
	want := 15 * time.Minute
	if active {
		want = 2 * time.Minute
	}
	if r.ID != "bx_owned" || r.Key == "" || d != want {
		return problem.Invalid
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case p.calls <- active:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-p.finish:
		return err
	}
}

func (p *controlledPower) expect(t *testing.T, active bool) {
	t.Helper()
	select {
	case a := <-p.calls:
		if a != active {
			t.Fatalf("got active=%v, wanted %v", a, active)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no power transition")
	}
}

func TestWakeAtEitherPlace(t *testing.T) {
	for name, p := range map[string]placestest.Setup{
		"computer": placestest.NewComputer().Setup(),
		"sandbox":  placestest.NewSandboxes().Setup(),
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			r := places.Ref{Key: "token", Asked: time.Now()}
			var options places.Options
			if p.Options != nil {
				options = p.Options(r.Key)
			}
			env, err := p.Service.Create(ctx, r, options)
			check(t, err)
			r.ID = env
			db := storetest.Open(t, events.Schema, places.Schema, Schema)
			s := New(db, events.New(), registry{&linktest.Machine{}}, placestest.Config())
			place := s.usePlace(t, p.Service)
			s.life = ctx
			check(t, db.Write(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO machines(place,id,host,token,environment) VALUES(?,'m','h',?,?)`, place, r.Key, r.ID)
				return err
			}))
			p.Sleep(r.ID)
			lease, err := s.Acquire(ctx, "m")
			check(t, err)
			if state, err := p.Service.State(ctx, r); err != nil || state != places.Awake {
				t.Fatal("work did not wake the Machine", state, err)
			}
			// If the Machine falls asleep, releasing the last lease must not wake it.
			p.Sleep(r.ID)
			lease.Release()
			s.workers.Wait()
			if state, err := p.Service.State(ctx, r); err != nil || state != places.Asleep {
				t.Fatal("release woke the Machine", state, err)
			}
			check(t, db.Write(ctx, func(tx *store.Tx) error { return s.Restart(tx, "m", "restart") }))
			current, err := s.read(ctx, "m")
			check(t, err)
			s.restart(current)
			check(t, s.WaitReady(ctx, "m"))
			if state, err := p.Service.State(ctx, r); err != nil || state != places.Awake {
				t.Fatal("restart failed", state, err)
			}
		})
	}
}

func TestMachinePowerHolds(t *testing.T) {
	p := &controlledPower{calls: make(chan bool, 2), finish: make(chan error, 1)}
	db := storetest.Open(t, events.Schema, places.Schema, Schema)
	s := New(db, events.New(), nil, placestest.Config())
	s.usePlace(t, p)
	s.renewAfter = 25 * time.Millisecond
	check(t, s.Start(t.Context(), Handlers{}))
	defer s.Close()
	var id id.Machine
	check(t, db.Write(t.Context(), func(tx *store.Tx) error { var err error; id, err = s.Reserve(tx, Spec{}); return err }))
	r, err := s.read(t.Context(), id)
	check(t, err)
	hold := func() func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.holdLocked(id, r.token, "bx_owned")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	first, second := hold(), hold()
	p.expect(t, true)
	if err := db.Write(ctx, func(tx *store.Tx) error { return s.Remove(tx, id) }); !errors.Is(err, problem.Conflict) {
		t.Fatal("removed active Machine")
	}
	// A canceled caller must not cancel another caller's wake.
	impatient, stop := context.WithCancel(ctx)
	stop()
	if err := s.waitForPower(impatient, id); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	first()
	first()
	p.finish <- nil
	check(t, s.waitForPower(ctx, id))
	p.expect(t, true) // renewal while the second hold remains
	second()
	p.finish <- nil
	p.expect(t, false)
	// New work arrives during the idle call, so it must wait for
	// the next active call before it can start.
	third := hold()
	s.mu.RLock()
	ready := s.cycles[id].ready
	s.mu.RUnlock()
	select {
	case <-ready:
		t.Fatal("stale wake admitted new work")
	case <-p.calls:
		t.Fatal("concurrent idle and wake")
	case <-time.After(15 * time.Millisecond):
	}
	p.finish <- nil
	p.expect(t, true)
	p.finish <- nil
	check(t, s.waitForPower(ctx, id))
	third()
	p.expect(t, false)
	p.finish <- nil
	for {
		s.mu.RLock()
		idle := s.leases[id] == 0 && s.cycles[id] == nil
		s.mu.RUnlock()
		if idle {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("idle member did not exit")
		}
		time.Sleep(time.Millisecond)
	}
	last := hold()
	p.expect(t, true)
	p.finish <- problem.Unavailable
	if err := s.waitForPower(ctx, id); !errors.Is(err, problem.Unavailable) {
		t.Fatal("dispatched through failed wake")
	}
	st, err := s.Status(ctx, id)
	check(t, err)
	if !st.PowerProblem || st.Active != 1 {
		t.Fatal("missing power diagnostics")
	}
	p.expect(t, true)
	p.finish <- nil
	p.expect(t, true)
	st, err = s.Status(ctx, id)
	check(t, err)
	if st.PowerProblem {
		t.Fatal("renewal error did not clear")
	}
	s.Close()
	last()
	select {
	case <-p.calls:
		t.Fatal("shutdown reset the timer on running work")
	default:
	}
}

func TestRestorePowerBeforeReconciliation(t *testing.T) {
	db := storetest.Open(t, events.Schema, places.Schema, Schema)
	ctx := t.Context()
	p := &controlledPower{calls: make(chan bool, 2), finish: make(chan error, 1)}
	s := New(db, events.New(), nil, placestest.Config())
	place := s.usePlace(t, p)
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO machines(place,id,host,token,environment,command_holds) VALUES(?,'m','h','token','bx_owned',2)`, place)
		return err
	}))
	check(t, s.Start(ctx, Handlers{}))
	defer s.Close()
	p.expect(t, true)
	p.finish <- nil
	check(t, s.waitForPower(ctx, "m"))
	release := func(tx *store.Tx) error { return s.ReleaseCommand(tx, "m") }
	check(t, db.Write(ctx, release))
	if !s.busy("m") {
		t.Fatal("first completion released both leases")
	}
	check(t, db.Write(ctx, release))
	p.expect(t, false)
	p.finish <- nil
}

type sleepingRegistry struct{ registry }

func (r sleepingRegistry) Ready(id.Host) (int64, bool) { return 1, r.m.Info().Online }
func (r sleepingRegistry) Status(id.Host) (hosts.Status, error) {
	if !r.m.Info().Online {
		return hosts.Status{Problem: "host_timeout"}, nil
	}
	return hosts.Status{Ready: true, Online: true}, nil
}

func TestWakeAfterHostTimeout(t *testing.T) {
	db := storetest.Open(t, events.Schema, places.Schema, Schema)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	host := &linktest.Machine{}
	host.SetOnline(false)
	p := &controlledPower{calls: make(chan bool, 1), finish: make(chan error, 1)}
	s := New(db, events.New(), sleepingRegistry{registry{host}}, placestest.Config())
	place := s.usePlace(t, p)
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO machines(place,id,host,token,environment) VALUES(?,'m','h','token','bx_owned')`, place)
		return err
	}))
	check(t, s.Start(ctx, Handlers{}))
	defer s.Close()
	health := func() (h Health) {
		t.Helper()
		check(t, db.Read(ctx, func(tx *store.Tx) error { var err error; h, err = s.Health(tx, "m"); return err }))
		return h
	}
	done := make(chan error, 1)
	var lease Lease
	wake := func() {
		var err error
		lease, err = s.Acquire(ctx, "m")
		done <- err
	}
	go wake()
	p.expect(t, true)
	if v := health(); !v.Idle || v.Reason != "" {
		t.Fatal("timeout persisted while waking", v)
	}
	p.finish <- problem.Unavailable
	if err := <-done; !errors.Is(err, problem.Unavailable) {
		t.Fatal(err)
	}
	if v := health(); v.Idle || v.State != "not_answering" || !v.Restartable {
		t.Fatal("wake failure hidden", v)
	}
	go wake()
	p.expect(t, true)
	host.SetOnline(true)
	p.finish <- nil
	check(t, <-done)
	defer lease.Release()
	// Once there is a real user, a fresh timeout is not a sleeping Machine.
	host.SetOnline(false)
	if _, err := s.Acquire(ctx, "m"); !errors.Is(err, problem.Unavailable) {
		t.Fatal(err)
	}
}

// Give the external test real command handling without exposing Boat setup
// outside this test binary.
func (s *Service) SetTestPower(t *testing.T, calls chan bool, finish chan error) id.Place {
	return s.usePlace(t, &controlledPower{calls: calls, finish: finish})
}

type coldRoute struct {
	*controlledPower
	sleepingRegistry
	host     *linktest.Machine
	attempts int
}

func (r *coldRoute) Address(context.Context, places.Ref) (string, error) {
	return "new generation", nil
}

func (r *coldRoute) RefreshRoute(context.Context, id.Host, string) error {
	r.attempts++
	if r.attempts == 1 {
		// The provider reports awake, but the service isn't listening yet.
		return context.DeadlineExceeded
	}
	r.host.SetOnline(true)
	return nil
}

func TestColdRouteOutlastsFirstPinAttempt(t *testing.T) {
	db := storetest.Open(t, events.Schema, places.Schema, Schema)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	host := &linktest.Machine{}
	host.SetOnline(false)
	r := &coldRoute{
		controlledPower:  &controlledPower{calls: make(chan bool, 1), finish: make(chan error, 1)},
		sleepingRegistry: sleepingRegistry{registry{host}}, host: host,
	}
	s := New(db, events.New(), r, placestest.Config())
	place := s.usePlace(t, r)
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO machines(place,id,host,token,environment) VALUES(?,'m','h','token','bx_owned')`, place)
		return err
	}))
	check(t, s.Start(ctx, Handlers{}))
	defer s.Close()
	r.finish <- nil
	l, err := s.AcquireReady(ctx, "m")
	check(t, err)
	defer l.Release()
	if !l.Ready() || r.attempts != 2 {
		t.Fatal("wrong route or premature lease", r.attempts)
	}
}

// A provider cooldown can delay either the pin check on a changed route
// or the normal reconnect on the same route. Only the new URL works after
// a change, so waiting longer on the old one cannot help.
type delayedRoute struct {
	*coldRoute
	verifyFor time.Duration
	connect   bool
	problem   string
}

func (r *delayedRoute) Status(h id.Host) (hosts.Status, error) {
	st, err := r.coldRoute.Status(h)
	if !st.Online {
		st.Problem = r.problem
	}
	return st, err
}

func (r *delayedRoute) RefreshRoute(ctx context.Context, _ id.Host, _ string) error {
	if r.verifyFor == 0 {
		return nil // The saved route is still current.
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(r.verifyFor):
		if r.connect {
			r.host.SetOnline(true)
		}
		return nil
	}
}

func TestColdWakeThroughCooldown(t *testing.T) {
	for _, tc := range []struct {
		name, problem    string
		changed, connect bool
	}{
		{"frozen/new", "host_timeout", true, true},
		{"frozen/same", "host_timeout", false, true},
		{"offline/new", "connection", true, true},
		{"offline/same", "connection", false, true},
		{"no previous connection", "", true, true},
		{"verified but never online", "host_timeout", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				db := storetest.Open(t, events.Schema, places.Schema, Schema)
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
				defer cancel()
				host := &linktest.Machine{}
				host.SetOnline(false)
				r := &delayedRoute{
					coldRoute: &coldRoute{
						controlledPower:  &controlledPower{calls: make(chan bool, 1), finish: make(chan error, 1)},
						sleepingRegistry: sleepingRegistry{registry{host}}, host: host,
					},
					problem: tc.problem,
					connect: tc.connect,
				}
				s := New(db, events.New(), r, placestest.Config())
				place := s.usePlace(t, r)
				check(t, db.Write(ctx, func(tx *store.Tx) error {
					_, err := tx.Exec(`INSERT INTO machines(place,id,host,token,environment) VALUES(?,'m','h','token','bx_owned')`, place)
					return err
				}))
				check(t, s.Start(ctx, Handlers{}))
				defer s.Close()
				start := time.Now()
				if tc.changed {
					r.verifyFor = time.Minute
				} else {
					time.AfterFunc(time.Minute, func() { host.SetOnline(true) })
				}
				r.finish <- nil
				l, err := s.AcquireReady(ctx, "m")
				if !tc.connect {
					if !errors.Is(err, problem.Unavailable) || time.Since(start) != 80*time.Second {
						t.Fatalf("expected one bounded reconnect, got %v after %v", err, time.Since(start))
					}
					return
				}
				check(t, err)
				defer l.Release()
				if !l.Ready() || time.Since(start) < time.Minute {
					t.Fatal("admitted work before cooldown ended")
				}
			})
		})
	}
}
