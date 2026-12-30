package adaptertest

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
)

// Record simulates an application that persists the input and all events,
// then publishes the receipt. Round-trip through JSON like a durable log.
func Record(t *testing.T, p Provider, r adapter.Request, execute func(context.Context, provider.ToolCall) (provider.ToolResult, error)) provider.HistoryTurn {
	t.Helper()
	events := []provider.Event{{RunID: r.RunID, Item: r.UserMessage()}}
	result, err := p.Run(t.Context(), r, provider.Handlers{
		OnToolCall: execute,
		OnEvent: func(_ context.Context, e provider.Event) error {
			if e.RunID != r.RunID || int(e.Sequence) != len(events) {
				return errors.New("unexpected historical callback")
			}
			events = append(events, e)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	CheckContext(t, p, r.SessionID, result)
	raw, err := json.Marshal(provider.HistoryTurn{Events: events, FinalSequence: result.FinalSequence})
	if err != nil {
		t.Fatal(err)
	}
	var saved provider.HistoryTurn
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	return saved
}

func Lookup(_ context.Context, c provider.ToolCall) (provider.ToolResult, error) {
	if c.Name != "lookup" {
		return provider.ToolResult{}, errors.New("replayed historical tool")
	}
	return provider.ToolResult{Text: c.ID, IsError: c.ID == "t2"}, nil
}

func Return(t *testing.T, open func() Provider, r adapter.Request) {
	t.Helper()
	ctx := t.Context()
	p := open()
	r.Input = "first local question"
	r.RunID = "one"
	log := provider.History{Turns: []provider.HistoryTurn{Record(t, p, r, Lookup)}}
	before, err := p.SessionStatus(ctx, r.SessionID)
	if err != nil || before.LastCommitted == nil || before.LastCommitted.History.Turns != 1 {
		t.Fatal(before, err)
	}
	log.Turns = append(log.Turns, History().Turns...)
	r.Input = "after switch"
	r.RunID = "two"
	opts := provider.HandoffOptions{IncludeTools: true}
	prepare := func() *provider.Handoff {
		h, err := p.PrepareReturn(ctx, r, log, opts)
		if err != nil {
			t.Fatal(err)
		}
		if h.Report().IncludedTurns != 1 || h.Report().ReusedTurns != 1 || strings.Contains(h.Preview(), "first local question") || !strings.Contains(h.Preview(), "earlier result") {
			t.Fatal("wrong suffix", h.Report())
		}
		return h
	}
	changed := r
	changed.Tools = nil
	if _, err := p.PrepareReturn(ctx, changed, log, opts); !errors.Is(err, provider.ErrConfigChanged) {
		t.Fatal("changed target", err)
	}
	log.Summary = "new"
	if _, err := p.PrepareReturn(ctx, r, log, opts); !errors.Is(err, provider.ErrHistoryDiverged) {
		t.Fatal("changed summary", err)
	}
	log.Summary = ""
	original := log.Turns[0].Events[0].Item
	log.Turns[0].Events[0].Item = provider.UserMessage{Text: "edited"}
	if _, err := p.PrepareReturn(ctx, r, log, opts); !errors.Is(err, provider.ErrHistoryDiverged) {
		t.Fatal("edited branch", err)
	}
	log.Turns[0].Events[0].Item = original
	if _, err := p.PrepareReturn(ctx, r, log, provider.HandoffOptions{MaxBytes: 10, AllowTrim: true}); !errors.Is(err, provider.ErrHistoryTooLarge) {
		t.Fatal("trimmed missing suffix", err)
	}
	r.Handoff = prepare()
	stop := errors.New("interrupt return")
	if _, err := p.Run(ctx, r, provider.Handlers{OnToolCall: Lookup, OnEvent: func(context.Context, provider.Event) error { return stop }}); !errors.Is(err, stop) || !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal("expected interruption", err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p = open()
	r.Handoff = nil
	if _, err := p.PrepareReturn(ctx, r, log, opts); !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal("pending return", err)
	}
	inspection, err := p.InspectRecovery(ctx, r.SessionID)
	if err != nil || !inspection.CanRollback {
		t.Fatal(inspection, err)
	}
	if len(inspection.Items) > 0 && inspection.Items[0] != (provider.UserMessage{Text: r.Input}) {
		t.Fatal("history leaked into user prompt")
	}
	if err := p.Rollback(ctx, r.SessionID); err != nil {
		t.Fatal(err)
	}
	after, err := p.SessionStatus(ctx, r.SessionID)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("lost source", after, err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p = open()
	r.Handoff = prepare()
	r.RunID = "retry"
	log.Turns = append(log.Turns, Record(t, p, r, Lookup))
	if _, err := p.Run(ctx, r, provider.Handlers{OnToolCall: Lookup}); !errors.Is(err, provider.ErrHistoryDiverged) {
		t.Fatal("stale plan executed", err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p = open()
	defer p.Close()
	r.Handoff = nil
	r.RunID = "three"
	r.Input = "resume"
	if _, err := p.PrepareReturn(ctx, r, log, provider.HandoffOptions{}); !errors.Is(err, provider.ErrHistoryDiverged) {
		t.Fatal("policy change ignored", err)
	}
	r.Handoff, err = p.PrepareReturn(ctx, r, log, opts)
	if err != nil || r.Handoff.Report().ReusedTurns != 3 || r.Handoff.Preview() != "" {
		t.Fatal("current head", err)
	}
	Record(t, p, r, Lookup)
	after, err = p.SessionStatus(ctx, r.SessionID)
	if err != nil || after.LastCommitted.History.Turns != 4 {
		t.Fatal(after, err)
	}
}
