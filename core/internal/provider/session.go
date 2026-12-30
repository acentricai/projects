package provider

import "context"

// Session is a lightweight handle. The first Run creates the native conversation.
// All handles for an ID share one durable configuration and admission lock.
type Session interface {
	Config(context.Context) (SessionConfig, error)
	// The updates apply to the next Run.
	UpdateSettings(context.Context, SettingsPatch) error
	UpdateInstructions(context.Context, string) error
	UpdateCompaction(context.Context, CompactionSettings) error

	// Run sends new input with any prepared history and waits through tool calls.
	// A nil error commits the turn and names the final assistant event. On error
	// the result is zero and earlier events stand. Check for ErrSessionLost
	// before doing anything else with the session. Overlapping runs return
	// ErrSessionBusy.
	Run(context.Context, RunRequest, Handlers) (Result, error)
	// Steer adds input to the running turn. It never starts another one, and
	// success alone does not mean that the input was recorded.
	Steer(context.Context, SteerRequest) (SteerReceipt, error)
	// Status reads active work or the local checkpoint without contacting the
	// provider. It is safe inside handlers.
	Status(context.Context) (SessionStatus, error)

	// PrepareHandoff renders selected history for the first Run of a new session.
	PrepareHandoff(context.Context, RunRequest, History, HandoffOptions) (*Handoff, error)
	// PrepareReturn checks the full history against this earlier session and
	// plans only the turns it has missed.
	PrepareReturn(context.Context, RunRequest, History, HandoffOptions) (*Handoff, error)

	// InspectRecovery reads native evidence about an interrupted run. It changes
	// nothing and runs no model. An idle session returns ErrNoRecoveryRequired.
	InspectRecovery(context.Context) (RecoveryReport, error)
	// Adopt commits a completion that was inspected and has not changed since.
	Adopt(context.Context, Adoption) (Result, error)
	// Rollback drops the interrupted run from future context. It does not undo
	// what the run did outside.
	Rollback(context.Context) error
}

type SessionConfig struct {
	ID           string
	Model        string
	Instructions string
	Tools        []Tool
	Settings     Settings
	Compaction   CompactionSettings
	Revision     uint64 // Assigned by the adapter. Leave zero at creation.
}

type RunRequest struct {
	RunID   string
	Input   string
	Images  []Image     `json:",omitempty"`
	Layout  InputLayout `json:",omitempty"`
	Handoff *Handoff
}

type Reasoning string
type Verbosity string

const (
	ReasoningDefault Reasoning = "default"
	ReasoningLow     Reasoning = "low"
	ReasoningMedium  Reasoning = "medium"
	ReasoningHigh    Reasoning = "high"
	ReasoningXHigh   Reasoning = "xhigh"
	ReasoningMax     Reasoning = "max"
	VerbosityDefault Verbosity = "default"
	VerbosityLow     Verbosity = "low"
	VerbosityMedium  Verbosity = "medium"
	VerbosityHigh    Verbosity = "high"
)

// Settings are requested preferences. A provider may restrict individual
// choices by model or account. Zero selects baseline effort. Every run asks for
// standard speed.
type Settings struct {
	Reasoning  Reasoning
	Persistent bool
	Verbosity  Verbosity
}

// SettingsPatch changes only supplied fields. Use ReasoningDefault or
// VerbosityDefault to clear a choice. Fixed reasoning and Persistent replace
// one another. Pass a pointer to false to leave Persistent without picking effort.
type SettingsPatch struct {
	Reasoning  Reasoning
	Persistent *bool
	Verbosity  Verbosity
}
