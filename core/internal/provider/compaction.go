package provider

import "context"

// CompactionSettings are fixed for the session. Zero selects native defaults.
// Codex sets a trigger. Claude derives its trigger from the policy window.
type CompactionSettings struct {
	CodexAutoCompactAt      int64
	ClaudeAutoCompactWindow int64
}

type CompactionStage string

const (
	CompactionStarted   CompactionStage = "started"
	CompactionCompleted CompactionStage = "completed"
	CompactionSkipped   CompactionStage = "skipped" // The native attempt ended without a boundary.
)

// CompactionUpdate describes a native boundary inside a run. Completion precedes durable
// commit. Token counts are optional and describe context, not billed usage.
type CompactionUpdate struct {
	Stage                     CompactionStage
	BeforeTokens, AfterTokens *int64
}

type CompactionHandler func(context.Context, CompactionUpdate) error
