package checkpoint

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/contextusage"
)

func CopyCompact(c *provider.CompactResult) *provider.CompactResult {
	if c == nil {
		return nil
	}
	out := *c
	snapshot := Copy(&provider.RunCheckpoint{Usage: c.Usage, Context: c.Context})
	out.Usage, out.Context = snapshot.Usage, snapshot.Context
	return &out
}

func validKey(id string) bool { return strings.TrimSpace(id) != "" && utf8.ValidString(id) }

func (r Record) validCompact() bool {
	if a := r.Compaction; a != nil && (!r.Pending || r.Interrupted != nil || r.LastCommitted == nil || !validKey(a.OperationID) || a.StartedAt.IsZero()) {
		return false
	}
	if c := r.LastCompaction; c != nil && (r.LastCommitted == nil || !validKey(c.OperationID) || c.CompletedAt.IsZero() || c.Context != nil && !contextusage.Valid(*c.Context)) {
		return false
	}
	return true
}

func ValidateCompact(req provider.CompactRequest) error {
	r := req.Config
	if !validKey(req.OperationID) || r.Input != "" || len(r.Layout) > 0 || len(r.Images) > 0 || r.RunID != "" || r.Handoff != nil {
		return provider.ErrInvalidRequest
	}
	return nil
}

// Compact writes intent against the untouched source. Stage can update
// the caller's local candidate binding only. The second write publishes it.
func (r *Record) Compact(ctx context.Context, req provider.CompactRequest, activate func(string, provider.CompactionAttempt), write func() error, stage func() (provider.CompactResult, error)) (provider.CompactResult, error) {
	var zero provider.CompactResult
	if r.Pending || r.LastCommitted == nil {
		return zero, provider.ErrSessionLost
	}
	if c := r.LastCompaction; c != nil && c.OperationID == req.OperationID {
		return *CopyCompact(c), nil
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	r.Pending = true
	r.Compaction = &provider.CompactionAttempt{OperationID: req.OperationID, StartedAt: time.Now().UTC()}
	activate(req.Config.SessionID, *r.Compaction)
	if err := write(); err != nil {
		return zero, err
	}
	result, err := stage()
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return zero, errors.Join(provider.ErrSessionLost, err)
	}
	result.OperationID = req.OperationID
	result.CompletedAt = time.Now().UTC()
	r.ClearPending()
	r.LastCompaction = CopyCompact(&result)
	if err := write(); err != nil {
		return zero, errors.Join(provider.ErrSessionLost, err)
	}
	return result, nil
}
