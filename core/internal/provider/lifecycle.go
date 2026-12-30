package provider

import "time"

// RuntimeOptions applies to one provider instance.
type RuntimeOptions struct {
	// MaxConcurrentRuns bounds simultaneous turns and recovery operations.
	// Zero means unlimited. Excess work fails immediately with ErrCapacityExceeded.
	MaxConcurrentRuns int
}

type SessionState string

const (
	SessionIdle             SessionState = "idle"
	SessionRunning          SessionState = "running"
	SessionWaitingForTools  SessionState = "waiting_for_tools"
	SessionCancelling       SessionState = "cancelling"
	SessionRecoveryRequired SessionState = "recovery_required"
	SessionRecovering       SessionState = "recovering"
)

// RunCheckpoint identifies the last committed Run in the current history.
// FinalSequence identifies the final assistant event in the application log.
type RunCheckpoint struct {
	EffectiveSettings *EffectiveSettings `json:",omitempty"`
	ConfigRevision    uint64             `json:",omitempty"`
	Settings          Settings           `json:",omitzero"`
	Steers            []SteerReceipt     `json:",omitempty"` // Every one that was sent, recorded or rejected. The loop relies on that.
	History           HistoryAnchor      `json:",omitzero"`
	Adopted           bool               `json:",omitempty"` // The application acknowledged a recovered completion.
	RunID             string
	FinalSequence     uint64
	CompletedAt       time.Time
	Usage             *Usage
	Context           *ContextUsage `json:",omitempty"` // final snapshot for this receipt only
}

// InterruptedRun identifies a pending attempt. It does not establish whether
// a model request was sent or whether any external action took effect.
type InterruptedRun struct {
	ConfigRevision uint64   `json:",omitempty"`
	Settings       Settings `json:",omitzero"`
	RunID          string
	StartedAt      time.Time
}

// SessionStatus is a local snapshot. RunID identifies an active turn.
// StartedAt is zero when idle or awaiting recovery. Model may be empty
// during rollback.
type SessionStatus struct {
	// ActiveRevision remains stable even when preferences change during Run.
	ActiveRevision   uint64 `json:",omitempty"`
	SessionID        string
	State            SessionState
	RunID            string
	Model            string
	StartedAt        time.Time
	PendingToolCalls int
	RunRef           *RunRef // Non-nil only while this attempt is available for steering.
	// Interrupted is set only when recovery is required for a known attempt.
	LastCommitted *RunCheckpoint
	Interrupted   *InterruptedRun
}

// RuntimeStats counts admitted work until native cleanup and callbacks finish.
// ActiveRuns includes recovery operations. ShuttingDown stays true after Close.
type RuntimeStats struct {
	ActiveRuns        int
	IdleSessions      int // Warm native conversations available for reuse.
	PendingToolCalls  int
	MaxConcurrentRuns int
	ShuttingDown      bool
}
