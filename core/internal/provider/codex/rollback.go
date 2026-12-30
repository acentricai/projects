package codex

import (
	"context"
	"errors"

	"github.com/acentricai/projects/core/internal/provider"
)

// A pending attempt can add at most one native turn. The checkpoint must
// still be the tail or its immediate predecessor, even after a crash.
func (b binding) canFork(turns []savedTurn) bool {
	if b.LastTurn == "" || b.LastCommitted == nil || !supported(b.Model) {
		return false
	}
	for _, t := range turns {
		if t.ID == b.LastTurn {
			return t.Status == "completed"
		}
	}
	return false
}

// Rollback publishes a verified, durable fork through the last committed
// turn. The original thread is never truncated or resumed by this method.
func (p *Provider) Rollback(ctx context.Context, account, id string) error {
	if account != p.account {
		return provider.ErrInvalidRequest
	}
	return p.withPending(ctx, id, func(ctx context.Context, key string, s *session, b binding) error {
		if b.Compaction != nil {
			b.ClearPending()
			return p.profile.record(key, b)
		}
		if b.FirstRun {
			return p.profile.replace(key, nil)
		}
		if b.ReturnSource != "" {
			if err := s.srv.verifyTail(ctx, b.ReturnSource, b.LastTurn); err != nil {
				return err
			}
			b.Thread, b.ReturnSource = b.ReturnSource, ""
			b.Attachment = ""
			b.ClearPending()
			return p.profile.record(key, b)
		}
		turns, err := s.srv.recentTurns(ctx, b.Thread, "notLoaded")
		if err != nil {
			return err
		}
		if !b.canFork(turns) {
			return ErrSessionLost
		}
		s.discard = true
		if err := p.fork(ctx, s, b); err != nil {
			return err
		}
		b.Thread = s.id
		b.Attachment = ""
		b.ClearPending()
		return p.profile.record(key, b)
	})
}

func (p *Provider) fork(ctx context.Context, s *session, b binding) error {
	return p.forkConfigured(ctx, s, b, nil)
}

func (p *Provider) forkConfigured(ctx context.Context, s *session, b binding, overrides obj) error {
	var fork threadResponse
	params := obj{
		"threadId": b.Thread, "lastTurnId": b.LastTurn, "excludeTurns": true, "ephemeral": false,
		"model": b.Model, "modelProvider": p.modelProvider, "cwd": p.profile.work,
		"approvalPolicy": "never", "sandbox": "read-only", "config": threadConfig(b.AutoCompactAt),
	}
	if overrides != nil {
		for _, k := range []string{"config", "baseInstructions", "developerInstructions"} {
			params[k] = overrides[k]
		}
	}
	p.restrict(params)
	err := s.srv.call(ctx, "thread/fork", params, &fork)
	if err != nil {
		return errors.Join(ErrSessionLost, err)
	}
	if fork.Thread.ID == "" || fork.Thread.ID == b.Thread || fork.Thread.ForkedFromID != b.Thread {
		return ErrIsolation
	}
	s.id = fork.Thread.ID
	if !p.validThread(fork, b.Model) {
		return ErrIsolation
	}

	return s.srv.verifyTail(ctx, s.id, b.LastTurn)
}

func (srv *server) verifyTail(ctx context.Context, id, last string) error {
	tail, err := srv.recentTurns(ctx, id, "notLoaded")
	if err != nil {
		return err
	}
	if last == "" || len(tail) == 0 || tail[0].ID != last || tail[0].Status != "completed" {
		return ErrSessionLost
	}
	return ctx.Err()
}
