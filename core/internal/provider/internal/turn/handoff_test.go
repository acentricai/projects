package turn_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
	"github.com/acentricai/projects/core/internal/provider/internal/turn"
)

func TestHandoffSelection(t *testing.T) {
	target := turn.Target{Adapter: "claude", Account: "a", Profile: "test"}
	req := adapter.Request{AccountID: "a", SessionID: "target", Model: "m", Input: "new"}
	for _, tools := range []bool{false, true} {
		for _, interim := range []bool{false, true} {
			history := adaptertest.History()
			history.Turns = append(history.Turns, history.Turns[0])
			opts := provider.HandoffOptions{IncludeTools: tools, IncludeInterim: interim}
			h, err := target.Prepare(req, history, opts)
			if err != nil {
				t.Fatal(err)
			}
			raw, report := h.Preview(), h.Report()
			if report.Format != provider.HandoffText || report.IncludedTurns != 2 || report.OmittedTurns != 0 || report.EncodedBytes != len(raw) || len(report.Digest) != 64 {
				t.Fatal(report)
			}
			if (report.OmittedToolPairs == 4) != !tools || (report.OmittedInterim == 2) != !interim {
				t.Fatal(report)
			}
			for _, v := range []string{"sensitive-run-id", "private-a", "private-b", "new"} {
				if strings.Contains(raw, v) {
					t.Fatal("unexpected", v)
				}
			}
			if strings.Count(raw, "previous answer") != 2 || strings.Count(raw, "previous question") != 2 || strings.Contains(raw, "interim progress") != interim || strings.Contains(raw, "earlier result") != tools || strings.Contains(raw, "retired") != tools {
				t.Fatal(raw)
			}
			if tools {
				for _, id := range []string{"call_history_0_2", "call_history_1_2", "call_history_0_3", "call_history_1_3"} {
					if strings.Count(raw, id) != 2 {
						t.Fatal("call pairing", id)
					}
				}
			}
			copy, err := target.Prepare(req, history, opts)
			if err != nil || copy.Report() != report || copy.Preview() != raw {
				t.Fatal("unstable plan", err)
			}
			history.Turns[0].Events[2].Item.(provider.ToolCall).Arguments[0] = 'x'
			history.Turns[1].Events[0].Item = nil
			if h.Preview() != raw || h.Report() != report {
				t.Fatal("snapshot alias")
			}
		}
	}
}

func TestHandoffInvalidHistory(t *testing.T) {
	target := turn.Target{Account: "a"}
	r := adapter.Request{AccountID: "a", SessionID: "s", Model: "m", Input: "now"}
	for name, edit := range map[string]func(*provider.HistoryTurn){
		"sequence":          func(h *provider.HistoryTurn) { h.Events[1].Sequence++ },
		"attempt":           func(h *provider.HistoryTurn) { h.Events[2].RunID = "other" },
		"final":             func(h *provider.HistoryTurn) { h.FinalSequence = 2 },
		"bounds":            func(h *provider.HistoryTurn) { h.FinalSequence = 10 },
		"user":              func(h *provider.HistoryTurn) { h.Events[0].Item = h.Events[6].Item },
		"second user":       func(h *provider.HistoryTurn) { h.Events[1].Item = h.Events[0].Item },
		"nil item":          func(h *provider.HistoryTurn) { h.Events[2].Item = nil },
		"malformed":         func(h *provider.HistoryTurn) { h.Events[2].Item.(provider.ToolCall).Arguments[0] = '[' },
		"duplicate":         func(h *provider.HistoryTurn) { h.Events[2].Item = h.Events[3].Item },
		"orphan":            func(h *provider.HistoryTurn) { h.Events[2].Item = h.Events[1].Item },
		"unresolved":        func(h *provider.HistoryTurn) { h.Events[4].Item = h.Events[1].Item },
		"duplicate outcome": func(h *provider.HistoryTurn) { h.Events[5].Item = h.Events[4].Item },
		"UTF8":              func(h *provider.HistoryTurn) { h.Events[1].Item = provider.AssistantMessage{Text: "\xff"} },
	} {
		t.Run(name, func(t *testing.T) {
			bad := adaptertest.History()
			edit(&bad.Turns[0])
			bad.Turns = append(bad.Turns, adaptertest.History().Turns...)
			if _, err := target.Prepare(r, bad, provider.HandoffOptions{AllowTrim: true, MaxBytes: 300}); !errors.Is(err, provider.ErrInvalidHistory) {
				t.Fatal(err)
			}
		})
	}
}

func TestHandoffBindingAndBudget(t *testing.T) {
	target := turn.Target{Account: "a", Adapter: "claude", Profile: "one"}
	r := adapter.Request{AccountID: "a", SessionID: "s", Model: "m", Input: "now"}
	history := adaptertest.History()
	history.Summary = "你好 🌍"
	plan, err := target.Prepare(r, history, provider.HandoffOptions{})
	if err != nil {
		t.Fatal(err)
	}
	n := len(plan.Preview())
	opts := provider.HandoffOptions{MaxBytes: n}
	history.Turns = append(adaptertest.History().Turns, history.Turns...)
	history.Turns[0].Events[0].Item = provider.UserMessage{Text: "omit old turn"}
	if _, err := target.Prepare(r, history, opts); !errors.Is(err, provider.ErrHistoryTooLarge) {
		t.Fatal(err)
	}
	opts.AllowTrim = true
	h, err := target.Prepare(r, history, opts)
	if err != nil || h.Preview() != plan.Preview() || h.Report().OmittedTurns != 1 || h.Report().OmittedToolPairs != 4 || h.Report().OmittedInterim != 2 {
		t.Fatal("wrong suffix", err)
	}
	opts.MaxBytes--
	if _, err := target.Prepare(r, history, opts); !errors.Is(err, provider.ErrHistoryTooLarge) {
		t.Fatal("newest turn was truncated", err)
	}
	r.Handoff = h
	r.RunID = "new-attempt"
	if err := target.Check(r); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*adapter.Request, *turn.Target){
		func(r *adapter.Request, t *turn.Target) { t.Adapter = "antigravity" },
		func(r *adapter.Request, t *turn.Target) { t.Profile = "two" },
		func(r *adapter.Request, t *turn.Target) { r.AccountID = "b" },
		func(r *adapter.Request, t *turn.Target) { r.SessionID = "different" },
		func(r *adapter.Request, t *turn.Target) { r.Input += "new" },
		func(r *adapter.Request, t *turn.Target) { r.Model = "other" },
		func(r *adapter.Request, t *turn.Target) { r.Instructions = "other" },
		func(r *adapter.Request, t *turn.Target) { r.Tools = []provider.Tool{{Name: "another"}} },
		func(r *adapter.Request, t *turn.Target) { r.Handoff = &provider.Handoff{} },
	} {
		next, other := r, target
		change(&next, &other)
		if !errors.Is(other.Check(next), provider.ErrHandoffMismatch) {
			t.Error("stale plan accepted")
		}
	}
}

func TestHandoffTextEscaping(t *testing.T) {
	history := adaptertest.History()
	history.Summary = "use /usage and /learn"
	h := history.Turns[0]
	h.Events[2].Item = provider.ToolCall{ID: "private-a", Name: "retired", Arguments: []byte(`{"path":"a \/plan /usage \\/learn"}`)}
	target := turn.Target{Account: "a"}
	req := adapter.Request{AccountID: "a", SessionID: "s", Model: "m", Input: "now"}
	plan, err := target.Prepare(req, history, provider.HandoffOptions{IncludeTools: true, IncludeInterim: true})
	if err != nil {
		t.Fatal(err)
	}
	raw := plan.Preview()
	if strings.Contains(raw, " /") {
		t.Fatal("unescaped command")
	}
	var wire []json.RawMessage
	if err := json.Unmarshal([]byte(raw[strings.Index(raw, "["):strings.LastIndex(raw, "]")+1]), &wire); err != nil {
		t.Fatal(err)
	}
	var records []struct {
		Item struct{ Arguments struct{ Path string } }
	}
	if err := json.Unmarshal(wire[1], &records); err != nil || records[2].Item.Arguments.Path != `a /plan /usage \/learn` {
		t.Fatal("changed arguments", err)
	}
}

func TestSteeredHistory(t *testing.T) {
	req := adapter.Request{AccountID: "a", SessionID: "s", Model: "m", Input: "follow up"}
	events := []provider.Event{
		{RunID: "one", Item: provider.UserMessage{Text: "original"}},
		{RunID: "one", Sequence: 1, Item: provider.SteerMessage{MessageID: "private-1", Text: "change"}},
		{RunID: "one", Sequence: 2, Item: provider.AssistantMessage{Text: "interim"}},
		{RunID: "one", Sequence: 3, Item: provider.SteerMessage{MessageID: "private-2", Text: "another"}},
		{RunID: "one", Sequence: 4, Item: provider.AssistantMessage{Text: "final"}},
	}
	h := provider.History{Turns: []provider.HistoryTurn{{Events: events, FinalSequence: 4}}}
	for _, adapter := range []string{"claude", "antigravity"} {
		target := turn.Target{Adapter: adapter, Account: "a"}
		plan, err := target.Prepare(req, h, provider.HandoffOptions{})
		if err != nil {
			t.Fatal(err)
		}
		raw := plan.Preview()
		if strings.Contains(raw, "private-") || strings.Contains(raw, "interim") || strings.Count(raw, "user_message") != 3 || !strings.Contains(raw, "change") || !strings.Contains(raw, "another") || strings.Index(raw, "change") > strings.Index(raw, "another") {
			t.Fatal(raw)
		}
	}
	target := turn.Target{Adapter: "claude", Account: "a"}
	for _, bad := range []provider.SteerMessage{{MessageID: "private-1", Text: "again"}, {MessageID: "other", Text: " "}, {Text: "missing id"}} {
		events[3].Item = bad
		if _, err := target.Prepare(req, h, provider.HandoffOptions{}); !errors.Is(err, provider.ErrInvalidHistory) {
			t.Fatal(bad, err)
		}
	}
}
