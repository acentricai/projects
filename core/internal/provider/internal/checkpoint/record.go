// Package checkpoint persists run receipts alongside each native binding.
// The application owns all conversation content and tool outcomes.
package checkpoint

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/contextusage"
)

// Record is embedded in bindings so the native position and run receipt
// change in one atomic replacement. Pending also covers older checkpoints
// and lost transcripts for which no particular run was dispatched.
type Record struct {
	Compaction     *provider.CompactionAttempt `json:",omitempty"`
	LastCompaction *provider.CompactResult     `json:",omitempty"`
	SteerLog       []SteerIntent               `json:",omitempty"`
	Pending        bool
	LastCommitted  *provider.RunCheckpoint  `json:",omitempty"`
	Interrupted    *provider.InterruptedRun `json:",omitempty"`
	PromptLayout   provider.InputLayout     `json:",omitempty"`
	PromptImages   provider.ImageDigest     `json:",omitempty"`
	PromptID       string                   `json:",omitempty"` // native user-message ID of the pending attempt
}

func (r *Record) Begin(id string, started time.Time, promptID string) {
	r.Pending = true
	r.Interrupted = &provider.InterruptedRun{RunID: id, StartedAt: started}
	r.PromptID = promptID
	r.PromptLayout = nil
	r.PromptImages = ""
}

func (r *Record) BeginRequest(req provider.Request, id string, started time.Time, promptID string) {
	r.Begin(id, started, promptID)
	r.PromptLayout = slices.Clone(req.Layout)
	r.PromptImages = provider.DigestImages(req.Images)
	r.Interrupted.ConfigRevision, r.Interrupted.Settings = req.ConfigRevision, req.Settings
}

func (r *Record) ClearPending() {
	r.Compaction = nil
	r.SteerLog = nil
	r.Pending = false
	r.Interrupted = nil
	r.PromptID = ""
	r.PromptLayout = nil
	r.PromptImages = ""
}

func (r *Record) Commit(result provider.Result) provider.Result {
	var steers []provider.SteerReceipt
	for _, intent := range r.SteerLog {
		steers = append(steers, intent.Receipt)
	}
	var revision uint64
	var settings provider.Settings
	if r.Interrupted != nil {
		revision, settings = r.Interrupted.ConfigRevision, r.Interrupted.Settings
	}
	result.ConfigRevision, result.Settings = revision, settings
	r.ClearPending()
	r.LastCompaction = nil
	r.LastCommitted = Copy(&provider.RunCheckpoint{
		ConfigRevision: revision, Settings: settings, RunID: result.RunID, FinalSequence: result.FinalSequence, CompletedAt: time.Now().UTC(),
		EffectiveSettings: result.EffectiveSettings, Usage: result.Usage, Context: result.Context, Steers: steers,
	})
	return result
}

func (r *Record) Adopt(result provider.Result) provider.Result {
	result.EffectiveSettings = nil
	result.Context = nil // Replay cannot establish a fresh measurement.
	result = r.Commit(result)
	r.LastCommitted.Adopted = true
	return result
}

func (r Record) Valid() bool {
	if r.Interrupted != nil && (!r.Pending || r.Interrupted.RunID == "" || r.Interrupted.StartedAt.IsZero()) {
		return false
	}
	if !r.validCompact() || !r.validSteers() {
		return false
	}
	if !r.PromptImages.Valid() || r.PromptImages != "" && r.PromptID == "" || r.PromptID != "" && r.Interrupted == nil {
		return false
	}
	c := r.LastCommitted
	if c == nil {
		return true
	}
	if c.RunID == "" || c.FinalSequence == 0 || c.CompletedAt.IsZero() {
		return false
	}
	if c.EffectiveSettings != nil {
		e := c.EffectiveSettings
		if c.Adopted || c.ConfigRevision == 0 || *e == (provider.EffectiveSettings{}) || e.Reasoning == provider.ReasoningDefault || e.Verbosity == provider.VerbosityDefault {
			return false
		}
		evidence := provider.Settings{Reasoning: e.Reasoning, Speed: e.Speed, Verbosity: e.Verbosity, Persistent: e.Persistent != nil && *e.Persistent}
		if evidence.Validate() != nil {
			return false
		}
	}
	if c.Context != nil && (c.Adopted || !contextusage.Valid(*c.Context)) {
		return false
	}
	a := c.History
	if a == (provider.HistoryAnchor{}) {
		return true
	}
	if c.Adopted || a.Turns <= 0 || !a.Imported && (a.IncludeTools || a.IncludeInterim) {
		return false
	}
	for _, s := range []string{a.Configuration, a.Digest} {
		if len(s) != 64 {
			return false
		}
		if _, err := hex.DecodeString(s); err != nil {
			return false
		}
	}
	return true
}

func clone[T any](v *T) *T {
	if v == nil {
		return nil
	}
	return new(*v)
}

// Copy keeps user-controlled pointers out of the live checkpoint index.
func Copy(c *provider.RunCheckpoint) *provider.RunCheckpoint {
	out := clone(c)
	if out != nil {
		out.Steers = slices.Clone(c.Steers)
		if c.EffectiveSettings != nil {
			out.EffectiveSettings = clone(c.EffectiveSettings)
			out.EffectiveSettings.Persistent = clone(c.EffectiveSettings.Persistent)
		}
	}
	if out != nil && c.Usage != nil {
		u := c.Usage
		out.Usage = &provider.Usage{
			InputTokens:       clone(u.InputTokens),
			CachedInputTokens: clone(u.CachedInputTokens),
			CacheWriteTokens:  clone(u.CacheWriteTokens),
			OutputTokens:      clone(u.OutputTokens),
		}
	}
	if out != nil && c.Context != nil {
		out.Context = clone(c.Context)
		out.Context.AutoCompactAt = clone(c.Context.AutoCompactAt)
	}
	return out
}

func (r Record) Status(id, model string) provider.SessionStatus {
	s := provider.SessionStatus{SessionID: id, Model: model, State: provider.SessionIdle, LastCommitted: Copy(r.LastCommitted), Interrupted: clone(r.Interrupted), Compaction: clone(r.Compaction), LastCompaction: CopyCompact(r.LastCompaction)}
	if r.Pending {
		s.State = provider.SessionRecoveryRequired
	}
	return s
}

// UUID is independent of the application RunID, which may be reused or
// contain data that should never be forwarded to a native harness.
func UUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
