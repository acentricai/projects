// Package adapter holds what the adapters share with their helpers and Core does
// not need: a run together with the whole configuration of its session.
package adapter

import (
	"context"

	"github.com/acentricai/projects/core/internal/provider"
)

// Request is one run with the saved configuration of its session. Only the
// session handles and tests build one. The adapter refuses it if the
// configuration has changed since.
type Request struct {
	AccountID    string
	SessionID    string
	RunID        string // Not a key for retries. Empty makes a new one.
	Model        string
	Instructions string
	Input        string
	Images       []provider.Image     `json:",omitempty"`
	Layout       provider.InputLayout `json:",omitempty"`
	Tools        []provider.Tool

	ConfigRevision uint64
	Settings       provider.Settings           `json:",omitzero"`
	Compaction     provider.CompactionSettings `json:",omitzero"`
	Handoff        *provider.Handoff           `json:"-"`
}

// UserMessage returns the first item of the turn for the event log.
func (r Request) UserMessage() provider.UserMessage {
	return provider.RunRequest{Input: r.Input, Images: r.Images}.UserMessage()
}

// Adapter runs the sessions of one account. The handles in package lifecycle turn
// it into a provider.Session.
type Adapter interface {
	Run(context.Context, Request, provider.Handlers) (provider.Result, error)
	Steer(context.Context, provider.SteerRequest) (provider.SteerReceipt, error)
	SessionStatus(ctx context.Context, session string) (provider.SessionStatus, error)
	PrepareHandoff(Request, provider.History, provider.HandoffOptions) (*provider.Handoff, error)
	PrepareReturn(context.Context, Request, provider.History, provider.HandoffOptions) (*provider.Handoff, error)
	InspectRecovery(ctx context.Context, session string) (provider.RecoveryReport, error)
	Adopt(ctx context.Context, session string, a provider.Adoption) (provider.Result, error)
	Rollback(ctx context.Context, session string) error
	ValidateSettings(ctx context.Context, model string, s provider.Settings) error
}
