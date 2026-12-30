package codex

import (
	"context"
	"errors"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

func (s *server) exited() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// checkout pins one server generation to the operation. Replacement only
// happens before dispatch. No RPC from an old turn can reach the new server.
func (p *Provider) checkout(ctx context.Context, key string) (*session, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p.mu.Lock()
		if wait := p.transition; wait != nil {
			p.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		p.disarmTimer()
		if p.srv != nil && !p.srv.exited() {
			s := p.sessions[key]
			delete(p.sessions, key)
			if s == nil {
				s = &session{srv: p.srv}
			}
			p.inUse++
			p.mu.Unlock()
			return s, nil
		}
		// Allow already-failed turns to unwind on their original server.
		// One caller starts the replacement and the others wait cancellably.
		old := p.detach()
		p.mu.Unlock()
		if old != nil {
			old.close()
		}
		srv, err := p.restart(ctx)
		p.mu.Lock()
		p.srv = srv
		p.finishTransition()
		if err == nil {
			p.inUse++
		}
		p.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &session{srv: srv}, nil
	}
}

func (p *Provider) restart(ctx context.Context) (*server, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := checkVersion(ctx, p.binary); err != nil {
		return nil, err
	}
	return p.launch(ctx)
}

// checkin runs before the per-session reservation is released. Unsubscribe
// removes the subscription, but Codex may still retain native memory. Retire
// the whole worker at the next quiet point once the warm cache overflows.
func (p *Provider) checkin(key string, s *session, err *error) {
	lost := errors.Is(*err, ErrWorkerLost)
	p.mu.Lock()
	// Every session on the dead app-server lost its worker. But a late
	// callback may unwind after checkout installed a new generation. Never
	// retire that replacement on behalf of an old turn.
	if s.srv != p.srv {
		p.mu.Unlock()
		return
	}
	if lost && s.srv.exited() {
		*err = errors.Join(*err, provider.ErrRuntimeLost)
	}
	if s.id != "" && !s.srv.exited() {
		if !s.discard && len(p.sessions) < p.maxIdle {
			p.sessions[key] = s
		} else {
			p.discarded++
			if p.inUse > 1 || len(p.sessions)+p.discarded <= p.maxIdle {
				p.mu.Unlock()
				s.srv.cleanup("thread/unsubscribe", s.id, "")
				p.mu.Lock()
				if s.srv != p.srv {
					p.mu.Unlock()
					return
				}
			}
		}
	}
	p.inUse--
	if p.inUse == 0 {
		if len(p.sessions)+p.discarded > p.maxIdle || p.srv.exited() {
			p.retire()
			return
		}
		p.armTimer()
	}
	p.mu.Unlock()
}

// All timer and transition changes are protected by mu. A timer already
// firing when a new turn starts must never retire a replacement worker.
func (p *Provider) disarmTimer() {
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
}

func (p *Provider) armTimer() {
	var timer *time.Timer
	timer = time.AfterFunc(p.idleTimeout, func() {
		p.mu.Lock()
		if p.timer != timer || p.inUse != 0 {
			p.mu.Unlock()
			return
		}
		p.retire()
	})
	p.timer = timer
}

func (p *Provider) detach() *server {
	p.disarmTimer()
	old := p.srv
	p.srv = nil
	clear(p.sessions)
	p.inUse = 0
	p.discarded = 0
	p.transition = make(chan struct{})
	return old
}

func (p *Provider) finishTransition() {
	close(p.transition)
	p.transition = nil
}

// retire consumes the lock, keeping the profile reserved while the old
// process exits. No other process may start on that home until it finishes.
func (p *Provider) retire() {
	old := p.detach()
	p.mu.Unlock()
	old.close()
	p.mu.Lock()
	p.finishTransition()
	p.mu.Unlock()
}

// The lifecycle manager has already waited for all operations. An idle
// timer can still own the server, so wait for that teardown too.
func (p *Provider) closeWorker() error {
	p.mu.Lock()
	wait := p.transition
	if p.srv != nil {
		p.retire()
	} else {
		p.mu.Unlock()
		if wait != nil {
			<-wait
		}
	}
	return p.profile.unlock()
}
