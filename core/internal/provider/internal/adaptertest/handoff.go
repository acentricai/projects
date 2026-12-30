package adaptertest

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
)

// History has two overlapping calls that finish in reverse order. Repeating a
// turn deliberately reuses its source IDs.
func History() provider.History {
	var events []provider.Event
	for i, v := range []provider.Item{
		provider.UserMessage{Text: "previous question"},
		provider.AssistantMessage{Text: "interim progress"},
		provider.ToolCall{ID: "private-a", Name: "retired", Arguments: []byte(`{"old":1}`)},
		provider.ToolCall{ID: "private-b", Name: "retired", Arguments: []byte(`{"old":2}`)},
		provider.ToolFinished{CallID: "private-b", Result: provider.ToolResult{Text: "missing", IsError: true}},
		provider.ToolFinished{CallID: "private-a", Result: provider.ToolResult{Text: "earlier result"}},
		provider.AssistantMessage{Text: "previous answer"},
	} {
		events = append(events, provider.Event{RunID: "sensitive-run-id", Sequence: uint64(i), Item: v})
	}
	return provider.History{Summary: "earlier summary", Turns: []provider.HistoryTurn{{Events: events, FinalSequence: 6}}}
}

func Prepare(t *testing.T, p Provider, r adapter.Request) *provider.Handoff {
	t.Helper()
	history := History()
	history.Turns = append(history.Turns, history.Turns[0])
	plan, err := p.PrepareHandoff(r, history, provider.HandoffOptions{IncludeTools: true, IncludeInterim: true})
	if err != nil {
		t.Fatal(err)
	}
	if s, err := p.SessionStatus(t.Context(), r.SessionID); err != nil || s.State != provider.SessionIdle || s.LastCommitted != nil {
		t.Fatal("preparation changed the session", s, err)
	}
	if plan.Report().IncludedTurns != 2 || strings.Contains(plan.Preview(), "sensitive-run-id") || strings.Contains(plan.Preview(), "private-") {
		t.Fatal("bad plan")
	}
	return plan
}

// HandoffRollback interrupts the first turn, reconciles it after a restart,
// then explicitly starts over using the original plan and a new attempt ID.
func HandoffRollback(t *testing.T, open func() Provider, r adapter.Request) {
	t.Helper()
	ctx := t.Context()
	p := open()
	r.Handoff = Prepare(t, p, r)
	r.RunID = "stop"
	stop := errors.New("stop before effect")
	h := provider.Handlers{
		OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
			t.Error("unexpected tool")
			return provider.ToolResult{}, stop
		},
		OnEvent: func(_ context.Context, e provider.Event) error {
			if e.Sequence != 1 {
				t.Error("historical callback")
			}
			return stop
		},
	}
	if _, err := p.Run(ctx, r, h); !errors.Is(err, stop) || !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal("expected interrupted handoff", err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p = open()
	defer p.Close()
	if _, err := p.Run(ctx, r, h); !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal("pending handoff reran", err)
	}
	if err := p.Rollback(ctx, r.SessionID); err != nil {
		t.Fatal(err)
	}
	if s, err := p.SessionStatus(ctx, r.SessionID); err != nil || s.State != provider.SessionIdle || s.LastCommitted != nil {
		t.Fatal("stale target", s, err)
	}
	r.RunID = "retry"
	h.OnEvent = nil
	h.OnToolCall = func(_ context.Context, c provider.ToolCall) (provider.ToolResult, error) {
		return provider.ToolResult{Text: c.ID, IsError: c.ID == "t2"}, nil
	}
	if _, err := p.Run(ctx, r, h); err != nil {
		t.Fatal("retry", err)
	}
	if _, err := p.Run(ctx, r, h); !errors.Is(err, provider.ErrHandoffRequiresFreshSession) {
		t.Fatal("duplicate handoff", err)
	}
}
