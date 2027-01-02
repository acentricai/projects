package machines

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link/linktest"
)

// Neither a crash nor a retry may change the opaque step from the place.
type restartPlace struct {
	places.Service
	stops, resumes int
	fail           bool
}

func (b *restartPlace) Restart(ctx context.Context, r places.Ref, step string) (string, error) {
	const stop = "before stop: checkpoint 1"
	const resume = "before resume: checkpoint 2"
	switch step {
	case "":
		return stop, nil
	case stop:
		if b.stops == 0 {
			fault.Point("machines/restart/before-stop")
			if ctx.Err() != nil {
				return step, ctx.Err()
			}
			b.stops++
			fault.Point("machines/restart/after-stop")
		}
		if b.fail {
			return "", problem.Conflict
		}
		return resume, nil
	case resume:
		if b.resumes != 0 {
			return "", problem.Unavailable
		}
		fault.Point("machines/restart/before-resume")
		if ctx.Err() != nil {
			return step, ctx.Err()
		}
		b.resumes++
		fault.Point("machines/restart/after-resume")
		return "", nil
	}
	return step, problem.Invalid
}

func TestRestartRecovery(t *testing.T) {
	for _, point := range []string{"before-stop", "after-stop", "before-resume", "after-resume", "failed"} {
		t.Run(point, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			dir := storetest.Dir(t)
			b := &restartPlace{fail: point == "failed"}
			var place id.Place
			open := func() *Service {
				db, err := store.Open(ctx, dir, events.Schema, places.Schema, Schema)
				check(t, err)
				s := New(db, events.New(), registry{&linktest.Machine{}}, placestest.Config())
				place = s.usePlace(t, b)
				check(t, s.Start(ctx, Handlers{}))
				return s
			}
			closeCore := func(s *Service) { s.Close(); check(t, s.db.Close()) }
			s := open()
			m := id.New[id.Machine]()
			at, release := faulttest.Block(t, "machines/restart/"+point)
			defer release()
			check(t, s.db.Write(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT INTO machines(place,id,host,token,environment) VALUES(?,?,'host','token','bx')`, place, m); err != nil {
					return err
				}
				if err := s.Restart(tx, m, "same"); err != nil {
					return err
				}
				view, err := s.Health(tx, m)
				if view.State != "restarting" || view.Restartable {
					t.Error(view)
				}
				return err
			}))
			if !b.fail {
				select {
				case <-at:
				case <-ctx.Done():
					t.Fatal("point not reached")
				}
				if _, err := s.Acquire(ctx, m); !errors.Is(err, problem.Unavailable) {
					t.Fatal(err)
				}
				if err := s.db.Write(ctx, func(tx *store.Tx) error { return s.Remove(tx, m) }); !errors.Is(err, problem.Conflict) {
					t.Fatal(err)
				}
				s.cancel()
				release()
				closeCore(s)
				s = open()
			}
			defer closeCore(s)
			check(t, s.WaitReady(ctx, m))
			// A retry after recovering the reply must not start another cycle.
			check(t, s.db.Write(ctx, func(tx *store.Tx) error { return s.Restart(tx, m, "same") }))
			check(t, s.db.Read(ctx, func(tx *store.Tx) error {
				view, err := s.Health(tx, m)
				if view.State != "ready" || !view.Restartable || strings.Contains(view.Reason, "Nothing was forced") != b.fail || strings.Contains(view.Reason, "fresh start") != (point == "after-resume") {
					t.Error(view)
				}
				return err
			}))
			if b.stops != 1 || b.fail && b.resumes != 0 || !b.fail && b.resumes != 1 {
				t.Fatalf("unexpected calls: %+v", b)
			}
		})
	}
}

type renewingPlace struct {
	*restartPlace
	renewal *controlledPower
}

func (b renewingPlace) KeepAwake(ctx context.Context, r places.Ref, d time.Duration, active bool) error {
	return b.renewal.KeepAwake(ctx, r, d, active)
}

func TestRestartDrainsWake(t *testing.T) {
	db := storetest.Open(t, events.Schema, places.Schema, Schema)
	s := New(db, events.New(), registry{&linktest.Machine{}}, placestest.Config())
	p := &controlledPower{calls: make(chan bool, 1), finish: make(chan error, 1)}
	b := &restartPlace{}
	place := s.usePlace(t, renewingPlace{b, p})
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	check(t, s.Start(ctx, Handlers{}))
	defer s.Close()
	m := id.New[id.Machine]()
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO machines(place,id,host,token,environment) VALUES(?,?,'host','token','bx_owned')`, place, m)
		return err
	}))
	done := make(chan error, 1)
	go func() { _, err := s.Acquire(ctx, m); done <- err }()
	p.expect(t, true)
	at, release := faulttest.Block(t, "machines/restart/draining")
	defer release()
	check(t, db.Write(ctx, func(tx *store.Tx) error { return s.Restart(tx, m, "same") }))
	select {
	case <-at:
	case <-ctx.Done():
		t.Fatal("did not drain active wake")
	}
	p.finish <- nil
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("admitted pre-restart lease")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if b.stops != 0 {
		t.Fatal("stop raced automatic wake")
	}
	release()
	check(t, s.WaitReady(ctx, m))
	if b.stops != 1 || b.resumes != 1 {
		t.Fatal(b)
	}
}
