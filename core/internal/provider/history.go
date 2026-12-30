package provider

import (
	"errors"

	"github.com/acentricai/projects/core/internal/provider/internal/plan"
)

var (
	ErrReturnUnavailable           = errors.New("session has no verifiable history anchor")
	ErrHistoryDiverged             = errors.New("history, transfer policy or session head changed")
	ErrInvalidHistory              = errors.New("invalid or incomplete conversation history")
	ErrHistoryTooLarge             = errors.New("history exceeds handoff byte budget")
	ErrHandoffMismatch             = errors.New("handoff does not match the target request")
	ErrHandoffRequiresFreshSession = errors.New("handoff requires a new session")
)

// HistoryTurn is one committed or adopted turn, starting with the application's
// UserMessage at sequence zero. FinalSequence comes from its commit receipt.
type HistoryTurn struct {
	Events        []Event
	FinalSequence uint64
}

// History is ordered oldest first. Summary, when present, covers older
// material before Turns. The application controls provenance and permissions.
type History struct {
	Summary string
	Turns   []HistoryTurn
}

// HandoffOptions selects the history delivered to a new or returning session.
// Zero values transfer user and final assistant text without trimming.
type HandoffOptions struct {
	IncludeTools   bool // Both arguments and results of completed calls.
	IncludeInterim bool // Other visible assistant messages.
	MaxBytes       int  // Encoded history only. Zero uses DefaultHandoffBytes.
	AllowTrim      bool // Fresh handoffs only. Preserve the summary and newest turn.
}

const DefaultHandoffBytes = 64_000

// Handoff is an immutable, request-bound snapshot. Preview returns sensitive
// wire history without the fresh input. Report returns metadata by value.
type Handoff = plan.Handoff

// HistoryAnchor identifies a verified prefix of the application event log.
// A zero anchor means the adapter cannot safely infer the missing suffix.
type HistoryAnchor = plan.Anchor
type HandoffReport = plan.Report
type HandoffFormat = plan.Format

const (
	HandoffNative HandoffFormat = plan.Native
	HandoffText   HandoffFormat = plan.Text
)
