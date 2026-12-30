// Package adaptertest is the contract that every adapter must pass. The adapters
// call it from their own tests, against their real native program and a scripted
// model.
package adaptertest

import (
	"context"
	"errors"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
)

// Provider is an open adapter, with the session handles Core uses and the
// functions below them.
type Provider interface {
	provider.Provider
	adapter.Adapter
}

// Managed lets a test describe a run without creating its session first.
type Managed struct{ Provider }

// saved creates the session for its first request and fills in the revision. A
// request that differs from the saved configuration stays different.
func (m Managed) saved(ctx context.Context, r adapter.Request) (adapter.Request, error) {
	s, err := m.OpenSession(ctx, r.SessionID)
	if errors.Is(err, provider.ErrSessionNotFound) {
		s, err = m.CreateSession(ctx, provider.SessionConfig{ID: r.SessionID, Model: r.Model, Instructions: r.Instructions, Tools: r.Tools, Settings: r.Settings, Compaction: r.Compaction})
	}
	if err != nil {
		return r, err
	}
	c, err := s.Config(ctx)
	r.ConfigRevision = c.Revision
	return r, err
}

func (m Managed) Run(ctx context.Context, r adapter.Request, h provider.Handlers) (provider.Result, error) {
	r, err := m.saved(ctx, r)
	if err != nil {
		return provider.Result{}, err
	}
	return m.Provider.Run(ctx, r, h)
}

func (m Managed) PrepareHandoff(r adapter.Request, h provider.History, o provider.HandoffOptions) (*provider.Handoff, error) {
	r, err := m.saved(context.Background(), r)
	if err != nil {
		return nil, err
	}
	return m.Provider.PrepareHandoff(r, h, o)
}

func (m Managed) PrepareReturn(ctx context.Context, r adapter.Request, h provider.History, o provider.HandoffOptions) (*provider.Handoff, error) {
	r, err := m.saved(ctx, r)
	if err != nil {
		return nil, err
	}
	return m.Provider.PrepareReturn(ctx, r, h, o)
}
