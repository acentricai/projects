package machines

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
)

type cycle struct {
	signal   chan struct{}
	done     chan struct{}
	draining bool
	ready    chan struct{}
	settled  bool
	err      error
}

func (c *cycle) notify() {
	select {
	case c.signal <- struct{}{}:
	default:
	}
}

// One goroutine per active environment serializes wake, refresh and idle
// transitions. New users arriving during an idle PATCH wait for the
// following active PATCH. No provider call holds the registry lock.
func (s *Service) maintain(id id.Machine, token, environment string, c *cycle) {
	defer close(c.done)
	var protected bool
	for s.life.Err() == nil {
		s.mu.RLock()
		// A transition during a provider call is reflected in this
		// snapshot. Drain its signal before scheduling the next renewal.
		select {
		case <-c.signal:
		default:
		}
		active, ready, draining := s.leases[id] > 0, c.ready, c.draining
		wake := s.wakes[id]
		s.mu.RUnlock()
		waking := active && wake.host != "" && !wake.failed
		var err error
		attempted := active || protected
		if attempted && !draining {
			ctx, cancel := context.WithTimeout(s.life, 80*time.Second)
			duration := 15 * time.Minute
			if active {
				duration = 2 * time.Minute
			}
			service, e := s.machinePlace(ctx, id)
			err = e
			if err == nil {
				err = service.KeepAwake(ctx, places.Ref{ID: environment, Key: token}, duration, active)
			}
			if err == nil && active && !waking {
				s.refreshRoute(ctx, id, environment, token)
			}
			cancel()
			if err == nil {
				protected = active
			}
		}
		powerFailed := err != nil
		if waking && !draining {
			if powerFailed {
				if !errors.Is(err, problem.Offline) {
					err = problem.Unavailable.Errorf("Could not wake the Machine. Try again.")
				}
			} else {
				// One deadline after power for both route verification and the
				// live connection. Either can see a minute-long cooldown. Leave
				// time for the next renewal before the 120s power lease expires.
				ctx, cancel := context.WithTimeout(wake.ctx, 80*time.Second)
				s.verifyRoute(ctx, id, environment, token)
				err = s.awaitHost(ctx, wake.host)
				cancel()
				if err == context.DeadlineExceeded {
					err = problem.Unavailable.Errorf("The Machine did not reconnect after waking. Try again.")
				}
			}
		}
		s.mu.Lock()
		if c.draining {
			delete(s.cycles, id)
			c.err = link.ErrUnavailable
			if !c.settled {
				close(c.ready)
			}
			s.mu.Unlock()
			return
		}
		if ready != c.ready || active != (s.leases[id] > 0) {
			s.mu.Unlock()
			continue
		}
		if attempted {
			if powerFailed {
				s.powerProblems[id] = true
			} else {
				delete(s.powerProblems, id)
			}
		}
		if !active {
			delete(s.cycles, id)
			s.mu.Unlock()
			return
		}
		if waking {
			wake.cancel()
			if err == nil || err == errUpdating {
				delete(s.wakes, id)
			} else {
				wake.failed = true
				s.wakes[id] = wake
			}
		}
		// A renewal cannot change a failed wake's answer while callers
		// are still collecting it. The next first lease starts afresh.
		if !wake.failed || !c.settled {
			c.err = err
		}
		if !c.settled {
			c.settled = true
			close(ready)
		}
		s.mu.Unlock()
		delay := s.renewAfter
		if err != nil {
			delay = min(delay, 3*time.Second)
		}
		select {
		case <-s.life.Done():
			return
		case <-c.signal:
		case <-time.After(delay):
		}
	}
}

func (s *Service) beginCycle(id id.Machine, token, environment string) {
	c := &cycle{signal: make(chan struct{}, 1), ready: make(chan struct{}), done: make(chan struct{})}
	s.cycles[id] = c
	s.workers.Go(func() { s.maintain(id, token, environment, c) })
}

// holdLocked does no I/O. Recovery can restore all holds while offline.
func (s *Service) holdLocked(id id.Machine, token, environment string) func() {
	s.leases[id]++
	if token != "" && s.leases[id] == 1 {
		if s.wakes[id].failed {
			delete(s.wakes, id)
		}
		if c := s.cycles[id]; c != nil {
			c.ready, c.settled, c.err = make(chan struct{}), false, nil
			c.notify()
		} else {
			s.beginCycle(id, token, environment)
		}
	}
	return sync.OnceFunc(func() { s.release(id) })
}

func (s *Service) release(id id.Machine) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.leases[id]--
	if s.leases[id] == 0 {
		delete(s.leases, id)
		if wake, ok := s.wakes[id]; ok && !wake.failed {
			wake.cancel()
			delete(s.wakes, id)
		}
		if c := s.cycles[id]; c != nil {
			c.notify()
		}
	}
}

func (s *Service) waitForPower(ctx context.Context, id id.Machine) error {
	s.mu.RLock()
	c := s.cycles[id]
	if c == nil {
		s.mu.RUnlock()
		return link.ErrUnavailable
	}
	ready := c.ready
	s.mu.RUnlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.life.Done():
		return s.life.Err()
	case <-ready:
		s.mu.RLock()
		defer s.mu.RUnlock()
		return c.err
	}
}

// Once restart or removal has fenced new leases, finish any in-flight wake
// before stopping or deleting the environment. Wait outside the writer.
func (s *Service) drainPower(m id.Machine) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.cycles[m]; c != nil {
		c.draining = true
		if wake, ok := s.wakes[m]; ok {
			wake.cancel()
		}
		c.notify()
		return c.done
	}
	return nil
}

// A cold resume can invalidate the saved URL. Ask the place only after a wake or
// renewal for real work, never to check an idle sandbox. A failure here is
// not a failed power lease: the original route may still connect.
func (s *Service) refreshRoute(ctx context.Context, m id.Machine, environment, token string) {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	s.verifyRoute(ctx, m, environment, token)
}

func (s *Service) verifyRoute(ctx context.Context, m id.Machine, environment, token string) {
	registry, ok := s.hosts.(interface {
		RefreshRoute(context.Context, id.Host, string) error
	})
	if !ok {
		return
	}
	var h id.Host
	err := s.db.Read(ctx, func(tx *store.Tx) error { var err error; h, err = s.Host(tx, m); return err })
	if err != nil || s.hostStatus(h).Online {
		return
	}
	service, err := s.machinePlace(ctx, m)
	if err != nil {
		return
	}
	endpoint, err := service.Address(ctx, places.Ref{ID: environment, Key: token})
	if err == nil && endpoint != "" {
		// A changed generation makes the saved URL useless. The first
		// 10-second pin check can expire before the Host starts listening.
		// Retry that check, not the command, and never bypass a rejected pin.
		for ctx.Err() == nil && !s.hostStatus(h).Online {
			err = registry.RefreshRoute(ctx, h, endpoint)
			if err == nil || errors.Is(err, problem.Conflict) || errors.Is(err, problem.Invalid) || errors.Is(err, link.ErrDenied) || errors.Is(err, link.ErrInvalid) {
				break
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}
	if err != nil && !s.hostStatus(h).Online {
		machineFailure(m, "Machine Host reconnect failed", "route", err)
	}
}
