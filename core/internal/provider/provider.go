package provider

import (
	"context"
	"encoding/json"
)

// Provider is the open runtime of one signed-in account. Share it between all
// conversations of the account.
type Provider interface {
	// CreateSession stores the configuration. It contacts nobody.
	CreateSession(context.Context, SessionConfig) (Session, error)
	// OpenSession finds a stored session, also after a restart.
	OpenSession(ctx context.Context, id string) (Session, error)

	Account(context.Context) (Account, error)
	Models(context.Context) (Catalog, error)
	// ValidateSettings checks the current controls of a model without a prompt.
	ValidateSettings(ctx context.Context, model string, s Settings) error
	LimitReader

	Stats() RuntimeStats
	// Shutdown refuses new work and waits for the rest. When ctx ends, it cancels
	// what is left and returns ctx.Err() while cleaning up continues.
	Shutdown(context.Context) error
	// Close cancels active runs and waits for their callbacks. Never call it, or
	// Shutdown, inside a handler.
	Close() error
}

// Handlers are scoped to one Run. Honor cancellation in all callbacks.
// Return a Go error to stop execution. It is never sent to the model.
type Handlers struct {
	// OnCompaction receives native progress outside the conversation sequence.
	OnCompaction CompactionHandler
	// OnEvent is optional. Delivery is serial within a Run. A nil return
	// acknowledges the event. Store it before acknowledging for durability.
	OnEvent func(context.Context, Event) error
	// OnToolCall authorizes and executes a declared tool after its ToolCall
	// event is acknowledged. Calls may overlap. Validate arguments here.
	OnToolCall func(context.Context, ToolCall) (ToolResult, error)
}

// Result is returned only after successful completion and checkpointing.
// Text is the AssistantMessage at FinalSequence. Avoid storing a second copy.
type Result struct {
	ConfigRevision    uint64             `json:",omitempty"`
	Settings          Settings           `json:",omitzero"` // Requested snapshot at admission.
	EffectiveSettings *EffectiveSettings `json:",omitempty"`
	RunID             string
	FinalSequence     uint64
	Text              string
	Usage             *Usage        // nil when no turn total was reported
	Context           *ContextUsage `json:",omitempty"` // final snapshot, nil when unavailable
}

// Usage covers the whole turn. InputTokens includes both cache reads
// and writes. The two breakdown counters must not be added again.
// A nil counter is unavailable. A reported zero is a measurement.
type Usage struct {
	InputTokens       *int64
	CachedInputTokens *int64 // Cache reads.
	CacheWriteTokens  *int64 `json:",omitempty"` // Input written to cache.
	OutputTokens      *int64
}

// ContextBasis describes how the native runtime measured context occupancy.
type ContextBasis string

const (
	ContextLastResponse    ContextBasis = "last_response"    // latest response, including output
	ContextSessionEstimate ContextBasis = "session_estimate" // runtime estimate
	ContextSessionReported ContextBasis = "session_reported" // native session gauge
)

// ContextUsage measures context at the end of a run. It is independent of
// cumulative Usage. UsedTokens can decrease or exceed the effective window.
type ContextUsage struct {
	UsedTokens    int64
	WindowTokens  int64
	AutoCompactAt *int64 `json:",omitempty"` // token threshold, nil when unknown or disabled
	Basis         ContextBasis
}

type Tool struct {
	Name        string
	Description string
	InputSchema json.RawMessage
}
