package turn

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/plan"
)

// The same incremental encoding is used while a turn runs and when the
// application supplies its log. No transcript is needed in the checkpoint.
func hashEvent(h hash.Hash, e provider.Event) error {
	if !utf8.ValidString(e.RunID) {
		return provider.ErrInvalidHistory
	}
	if err := json.NewEncoder(h).Encode(e); err != nil {
		return provider.ErrInvalidHistory
	}
	return nil
}

// Configuration is shared with the text session store. Preserve its existing
// on-disk representation, including the equivalence of nil and empty tool lists.
func Configuration(r provider.Request) (string, error) {
	tools := r.Tools
	if tools == nil {
		tools = []provider.Tool{}
	}
	parts := []any{r.Model, r.Instructions, tools}
	if r.ConfigRevision != 0 {
		// Mutable preferences must not break continuity with the portable log.
		// Prepared plans still bind the entire request, including its revision.
		parts = []any{"session-v1", r.AccountID, r.SessionID, r.Model, tools}
	} else if r.Compaction != (provider.CompactionSettings{}) {
		parts = append(parts, r.Compaction)
	}
	data, err := json.Marshal(parts)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

func start(summary string) plan.Anchor {
	return plan.Anchor{Digest: fmt.Sprintf("%x", sha256.Sum256([]byte("history-v1\x00"+summary)))}
}

func advance(a plan.Anchor, events hash.Hash, final uint64) plan.Anchor {
	h := sha256.New()
	fmt.Fprintf(h, "%s:%d:", a.Digest, final)
	h.Write(events.Sum(nil))
	a.Turns++
	a.Digest = fmt.Sprintf("%x", h.Sum(nil))
	return a
}

func historyAnchor(history provider.History, prior plan.Anchor, opts provider.HandoffOptions) (plan.Anchor, error) {
	if len(history.Turns) < prior.Turns || prior.Imported && (prior.IncludeTools != opts.IncludeTools || prior.IncludeInterim != opts.IncludeInterim) {
		return plan.Anchor{}, provider.ErrHistoryDiverged
	}
	a := start(history.Summary)
	for i, t := range history.Turns {
		// Revalidate the prefix too. JSON alone can turn invalid UTF-8 into
		// replacement characters and obscure an edit.
		if i < prior.Turns {
			if _, _, _, err := selectTurn(t, i, provider.HandoffOptions{}); err != nil {
				return plan.Anchor{}, fmt.Errorf("turn %d: %w", i, err)
			}
		}
		events := sha256.New()
		for _, e := range t.Events {
			if err := hashEvent(events, e); err != nil {
				return plan.Anchor{}, fmt.Errorf("turn %d: %w", i, err)
			}
		}
		a = advance(a, events, t.FinalSequence)
		if a.Turns == prior.Turns && a.Digest != prior.Digest {
			return plan.Anchor{}, provider.ErrHistoryDiverged
		}
	}
	a.Imported = true
	a.IncludeTools = opts.IncludeTools
	a.IncludeInterim = opts.IncludeInterim
	return a, nil
}

// Anchor runs only after Finish. Standalone restores, legacy, adopted and
// trimmed histories lack a full prefix. Never restart their count at zero.
func (b *Bridge) Anchor(r provider.Request, fresh bool, last *provider.RunCheckpoint) plan.Anchor {
	var a plan.Anchor
	switch {
	case r.Handoff != nil:
		a = plan.Through(r.Handoff)
	case fresh:
		a = start("")
	case last != nil:
		a = last.History
	}
	if a.Digest == "" {
		return plan.Anchor{}
	}
	if a.Configuration == "" {
		config, err := Configuration(r)
		if err != nil {
			return plan.Anchor{}
		}
		a.Configuration = config
	}
	return advance(a, b.events, b.sequence)
}

// CheckHead runs under the native session reservation. A missing or replaced
// target cannot accidentally convert a return into a new conversation.
func CheckHead(h *provider.Handoff, exists bool, last *provider.RunCheckpoint) error {
	if h == nil {
		return nil
	}
	prior := plan.Prior(h)
	if prior.Turns > 0 {
		if !exists || last == nil || last.History != prior {
			return provider.ErrHistoryDiverged
		}
	} else if exists {
		return provider.ErrHandoffRequiresFreshSession
	}
	return nil
}

func (t Target) Return(ctx context.Context, p provider.Provider, r provider.Request, history provider.History, opts provider.HandoffOptions) (*provider.Handoff, error) {
	if err := validatePlan(r, opts); err != nil {
		return nil, err
	}
	if t.Account != r.AccountID {
		return nil, provider.ErrInvalidRequest
	}
	s, err := p.SessionStatus(ctx, r.SessionID)
	if err != nil {
		return nil, err
	}
	switch s.State {
	case provider.SessionRecoveryRequired:
		return nil, provider.ErrSessionLost
	case provider.SessionIdle:
	default:
		return nil, provider.ErrSessionBusy
	}
	if s.LastCommitted == nil || s.LastCommitted.History.Turns <= 0 || s.LastCommitted.History.Digest == "" {
		return nil, provider.ErrReturnUnavailable
	}
	config, err := Configuration(r)
	if err != nil {
		return nil, err
	}
	if s.Model != r.Model || s.LastCommitted.History.Configuration != config {
		return nil, provider.ErrConfigChanged
	}
	h, err := t.prepare(r, history, opts, s.LastCommitted.History)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return h, err
}
