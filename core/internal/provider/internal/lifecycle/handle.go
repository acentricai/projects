package lifecycle

import (
	"context"

	"github.com/acentricai/projects/core/internal/provider"
)

func (h *handle) request(ctx context.Context, in provider.RunRequest) (provider.Request, error) {
	c, err := h.Config(ctx)
	if err != nil {
		return provider.Request{}, err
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
	p, ok := h.s.p.(provider.Steering)
	if !ok {
		return provider.SteerReceipt{}, provider.ErrUnsupported
	}
	return p.Steer(ctx, r)
}

func (h *handle) Compact(ctx context.Context, id string, onProgress provider.CompactionHandler) (provider.CompactResult, error) {
	p, ok := h.s.p.(provider.Compactor)
	if !ok {
		return provider.CompactResult{}, provider.ErrUnsupported
	}
	r, err := h.request(ctx, provider.RunRequest{})
	if err != nil {
		return provider.CompactResult{}, err
	}
	return p.Compact(ctx, provider.CompactRequest{Config: r, OperationID: id, OnCompaction: onProgress})
}

func (h *handle) InspectRecovery(ctx context.Context) (provider.RecoveryReport, error) {
	return h.s.p.InspectRecovery(ctx, h.id)
}

func (h *handle) Rollback(ctx context.Context) error {
	return h.s.p.Rollback(ctx, h.s.account, h.id)
}

func (h *handle) Adopt(ctx context.Context, a provider.Adoption) (provider.Result, error) {
	return h.s.p.Adopt(ctx, h.s.account, h.id, a)
}
