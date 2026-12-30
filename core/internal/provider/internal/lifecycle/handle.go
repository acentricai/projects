package lifecycle

import (
	"context"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
)

func (h *handle) request(ctx context.Context, in provider.RunRequest) (adapter.Request, error) {
	c, err := h.Config(ctx)
	if err != nil {
		return adapter.Request{}, err
	}
	r := h.s.request(c)
	r.Layout = in.Layout
	r.Input, r.RunID, r.Handoff, r.Images = in.Input, in.RunID, in.Handoff, in.Images
	return r, nil
}

func (h *handle) Run(ctx context.Context, in provider.RunRequest, handlers provider.Handlers) (provider.Result, error) {
	r, err := h.request(ctx, in)
	if err != nil {
		return provider.Result{}, err
	}
	return h.s.p.Run(ctx, r, handlers)
}

func (h *handle) PrepareHandoff(ctx context.Context, in provider.RunRequest, history provider.History, opts provider.HandoffOptions) (*provider.Handoff, error) {
	r, err := h.request(ctx, in)
	if err != nil {
		return nil, err
	}
	return h.s.p.PrepareHandoff(r, history, opts)
}

func (h *handle) PrepareReturn(ctx context.Context, in provider.RunRequest, history provider.History, opts provider.HandoffOptions) (*provider.Handoff, error) {
	r, err := h.request(ctx, in)
	if err != nil {
		return nil, err
	}
	return h.s.p.PrepareReturn(ctx, r, history, opts)
}

func (h *handle) Status(ctx context.Context) (provider.SessionStatus, error) {
	return h.s.p.SessionStatus(ctx, h.id)
}

func (h *handle) Steer(ctx context.Context, r provider.SteerRequest) (provider.SteerReceipt, error) {
	if r.Run.SessionID != h.id {
		return provider.SteerReceipt{}, provider.ErrStaleRun
	}
	return h.s.p.Steer(ctx, r)
}

func (h *handle) InspectRecovery(ctx context.Context) (provider.RecoveryReport, error) {
	return h.s.p.InspectRecovery(ctx, h.id)
}

func (h *handle) Rollback(ctx context.Context) error {
	return h.s.p.Rollback(ctx, h.id)
}

func (h *handle) Adopt(ctx context.Context, a provider.Adoption) (provider.Result, error) {
	return h.s.p.Adopt(ctx, h.id, a)
}
