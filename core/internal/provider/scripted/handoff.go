package scripted

import (
	"context"
	"slices"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
	"github.com/acentricai/projects/core/internal/provider/internal/turn"
)

// A real adapter compares digests of the whole history. Here the runs that the
// session remembers are enough.

func (s *session) request(r provider.RunRequest) (turn.Target, adapter.Request) {
	c := s.config
	return turn.Target{Adapter: "scripted", Account: s.p.account}, adapter.Request{AccountID: s.p.account, SessionID: c.ID, RunID: r.RunID, Model: c.Model,
		Instructions: c.Instructions, Input: r.Input, Images: r.Images, Layout: r.Layout, Tools: c.Tools, ConfigRevision: c.Revision, Settings: c.Settings,
		Compaction: c.Compaction, Handoff: r.Handoff}
}

func (s *session) PrepareHandoff(_ context.Context, r provider.RunRequest, h provider.History, o provider.HandoffOptions) (*provider.Handoff, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	target, request := s.request(r)
	plan, err := target.Prepare(request, h, o)
	if err == nil {
		s.plan(plan, h, plan.Report().OmittedTurns == 0 && h.Summary == "")
	}
	return plan, err
}

func (s *session) PrepareReturn(_ context.Context, r provider.RunRequest, h provider.History, o provider.HandoffOptions) (*provider.Handoff, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch s.status.State {
	case provider.SessionRecoveryRequired:
		return nil, provider.ErrSessionLost
	case provider.SessionIdle:
	default:
		return nil, provider.ErrSessionBusy
	}
	if len(s.known) == 0 {
		return nil, provider.ErrReturnUnavailable
	}
	if len(h.Turns) < len(s.known) || !slices.Equal(runs(h)[:len(s.known)], s.known) {
		return nil, provider.ErrHistoryDiverged
	}
	target, request := s.request(r)
	o.AllowTrim = false
	plan, err := target.Prepare(request, provider.History{Turns: h.Turns[len(s.known):]}, o)
	if err == nil {
		s.plan(plan, h, true)
	}
	return plan, err
}

func runs(h provider.History) (out []string) {
	for _, t := range h.Turns {
		out = append(out, t.Events[0].RunID)
	}
	return out
}

// plan remembers what the session will know once a turn with this handoff commits.
// Nothing means that it knows only a part, so it cannot be returned to.
func (s *session) plan(h *provider.Handoff, history provider.History, whole bool) {
	s.planned = map[string][]string{h.Report().Digest: nil}
	if whole {
		s.planned[h.Report().Digest] = runs(history)
	}
}

// learn returns the runs that the session knows after this one.
func (s *session) learn(r provider.RunRequest) ([]string, error) {
	target, request := s.request(r)
	if err := target.Check(request); err != nil {
		return nil, err
	}
	known, partial := s.known, s.status.LastCommitted != nil && len(s.known) == 0
	if r.Handoff != nil {
		planned, ok := s.planned[r.Handoff.Report().Digest]
		if !ok {
			return nil, provider.ErrHandoffMismatch
		}
		known, partial = planned, planned == nil
	}
	if partial {
		return nil, nil
	}
	return append(slices.Clone(known), r.RunID), nil
}
