package machines

import (
	"context"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines/boat"
	"github.com/acentricai/projects/internal/link"
)

func (s *Service) PowerStatus(ctx context.Context, m id.Machine) (boat.PowerStatus, error) {
	r, err := s.read(ctx, m)
	if err != nil {
		return boat.PowerStatus{}, err
	}
	if r.token == "" {
		return boat.PowerStatus{State: "external"}, nil
	}
	if r.Environment == "" {
		return boat.PowerStatus{State: "unallocated"}, nil
	}
	return s.boat.Inspect(ctx, r.Environment, r.token)
}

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
		s.mu.RUnlock()
		var err error
		attempted := active || protected
		if attempted && !draining {
			ctx, cancel := context.WithTimeout(s.life, 80*time.Second)
			err = s.boat.Maintain(ctx, environment, token, active, boat.IdleSeconds)
			cancel()
			if err == nil {
				protected = active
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
			if err != nil {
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
		c.err = err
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
		c.notify()
		return c.done
	}
	return nil
}
