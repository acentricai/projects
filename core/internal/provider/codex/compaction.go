package codex

import (
	"context"
	"encoding/json"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
	"github.com/acentricai/projects/core/internal/provider/internal/turn"
)

var _ provider.Compactor = (*Provider)(nil)

func (p *Provider) Compact(ctx context.Context, req provider.CompactRequest) (provider.CompactResult, error) {
	var zero provider.CompactResult
	r := req.Config
	if err := checkpoint.ValidateCompact(req); err != nil {
		return zero, err
	}
	if _, err := turn.ValidateTools(r.Tools); err != nil {
		return zero, err
	}
	params, err := p.threadParams(r)
	if err != nil {
		return zero, err
	}
	data, err := json.Marshal(params)
	if err != nil {
		return zero, err
	}
	ctx, release, err := p.runtime.Begin(ctx, r, nil)
	if err != nil {
		return zero, err
	}
	defer release()
	key := digest([]byte(r.SessionID))
	b := p.profile.lookup(key)
	p.runtime.Previous(r.SessionID, b.LastCommitted, b.LastCompaction)
	if b.Thread == "" {
		return zero, provider.ErrSessionNotFound
	}
	if b.Pending {
		return zero, ErrSessionLost
	}
	fingerprint := digest(data)
	if r.ConfigRevision != 0 {
		fingerprint, err = turn.Configuration(r)
		if err != nil {
			return zero, err
		}
	}
	if fingerprint != b.Config {
		return zero, ErrConfigChanged
	}
	if b.LastTurn == "" || b.LastCommitted == nil {
		return zero, provider.ErrInvalidRequest
	}
	return b.Record.Compact(ctx, req, p.runtime.Compacting, func() error { return p.profile.record(key, b) }, func() (provider.CompactResult, error) {
		s, err := p.checkout(ctx, key)
		if err != nil {
			return zero, err
		}
		defer p.checkin(key, s)
		s.discard = true
		if err := p.checkExecution(ctx, s.srv); err != nil {
			return zero, err
		}
		if err := s.srv.verifyTail(ctx, b.Thread, b.LastTurn); err != nil {
			return zero, err
		}
		if s.id != "" {
			s.srv.cleanup("thread/unsubscribe", s.id, "")
			s.id = ""
		}
		var overrides obj
		if r.ConfigRevision != 0 {
			overrides = params
			b.AutoCompactAt = r.Compaction.CodexAutoCompactAt
			b.Attachment = digest(data)
		}
		if err := p.forkConfigured(ctx, s, b, overrides); err != nil {
			return zero, err
		}
		s.turnID = ""
		s.total = nil
		result, err := s.compact(ctx, b, req.OnCompaction)
		if err != nil {
			return zero, err
		}
		if err := s.srv.verifyTail(ctx, s.id, s.turnID); err != nil {
			return zero, err
		}
		b.Thread, b.LastTurn, b.Usage = s.id, s.turnID, s.total
		return result, nil
	})
}

func (s *session) compact(ctx context.Context, b binding, notify provider.CompactionHandler) (provider.CompactResult, error) {
	var result provider.CompactResult
	events, detach := s.srv.subscribe(s.id)
	defer detach()
	if err := s.srv.call(ctx, "thread/compact/start", obj{"threadId": s.id}, nil); err != nil {
		return result, err
	}
	started, complete, finished := false, false, false
	defer func() {
		if !finished && s.turnID != "" {
			s.srv.cleanup("turn/interrupt", s.id, s.turnID)
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-s.srv.done:
			return result, ErrWorkerLost
		case packet := <-events:
			var e event
			if json.Unmarshal(packet.Params, &e) != nil {
				return result, ErrProtocol
			}
			if packet.Method == "thread/settings/updated" {
				continue
			}
			if packet.Method == "turn/started" || packet.Method == "turn/completed" {
				e.TurnID = e.Turn.ID
			}
			if packet.Method == "thread/tokenUsage/updated" && e.TurnID != s.turnID {
				continue
			}
			if packet.Method == "turn/started" && s.turnID == "" {
				s.turnID = e.TurnID
			}
			if e.TurnID == "" || e.TurnID != s.turnID || e.TurnID == b.LastTurn {
				return result, ErrProtocol
			}
			switch packet.Method {
			case "turn/started":
			case "thread/tokenUsage/updated":
				s.total = e.TokenUsage.Total
				// Compaction replaces the last response gauge with an
				// estimate of the rewritten history. Totals track inference.
				result.Context = e.context(provider.ContextSessionEstimate, b.AutoCompactAt)
			case "item/started", "item/completed":
				if e.Item.Type != "contextCompaction" {
					return result, ErrIsolation
				}
				stage := provider.CompactionStarted
				if packet.Method == "item/started" {
					if started {
						return result, ErrProtocol
					}
					started = true
				} else {
					if complete || !started {
						return result, ErrProtocol
					}
					complete = true
					stage = provider.CompactionCompleted
				}
				if notify != nil {
					if err := notify(ctx, provider.CompactionUpdate{Stage: stage, Trigger: provider.CompactionManual}); err != nil {
						return result, err
					}
				}
			case "turn/completed":
				finished = true
				if e.Turn.Status != "completed" || !complete {
					return result, ErrProtocol
				}
				result.Usage = s.total.usage(b.Usage)
				if s.total == nil {
					s.total = &counts{}
				}
				return result, nil
			default:
				return result, ErrIsolation
			}
		}
	}
}
