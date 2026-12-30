package provider

// NativeRunState describes the native history of a pending attempt.
// It says nothing about callback delivery or external side effects.
type NativeRunState string

const (
	NativeRunUnknown     NativeRunState = "unknown"     // Missing, ambiguous or still in progress.
	NativeRunAbsent      NativeRunState = "absent"      // History ends at the previous checkpoint.
	NativeRunInterrupted NativeRunState = "interrupted" // Matched attempt stopped short of completion.
	NativeRunCompleted   NativeRunState = "completed"   // Native terminal evidence, without a commit of ours.
)

// RecoveryReport is a snapshot. Items are visible native history in transcript
// order, without application event sequences. Even a recorded tool result
// cannot prove whether an external effect happened. Reconcile it separately.
type RecoveryReport struct {
	RunID        string         // Empty when no specific attempt is known.
	Ended        bool           // Nothing of the attempt runs any more. False if that is not known.
	Steers       []SteerReceipt // Unmatched intents remain uncertain.
	NativeState  NativeRunState
	Items        []Item
	ItemsPartial bool   // History may be incomplete or the attempt could not be verified.
	CanRollback  bool   // A rollback point is available, or this was the first turn.
	CanAdopt     bool   // The native turn qualifies for review.
	EvidenceID   string // Opaque snapshot identifier, set only for an adoption candidate.
}

// Adoption acknowledges a specific inspected completion. Persist the visible
// items and reconcile external effects before setting Reconciled. The adapter
// never infers the application's sequence number from transcript order.
type Adoption struct {
	RunID         string
	EvidenceID    string
	FinalSequence uint64 // Positive sequence of the saved final assistant event.
	Reconciled    bool
}
