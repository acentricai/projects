package codex

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
)

func TestUsageGaps(t *testing.T) {
	if (*counts)(nil).usage(nil) != nil {
		t.Fatal("invented usage")
	}
	current := &counts{InputTokens: new(int64(200)), CachedInputTokens: new(int64(0))}
	first := current.usage(nil)
	if first.OutputTokens != nil || first.CachedInputTokens == nil || *first.CachedInputTokens != 0 || *first.InputTokens != 200 {
		t.Fatal(first)
	}
	for _, prior := range []*counts{{}, {InputTokens: new(int64(201))}} {
		if current.usage(prior).InputTokens != nil {
			t.Fatal("reported delta after reset or missing baseline")
		}
	}
}

func TestRestoreRejectsAmbiguousHistory(t *testing.T) {
	user := provider.UserMessage{Text: "request"}
	call := provider.ToolCall{ID: "a", Name: "lookup", Arguments: json.RawMessage("{}")}
	done := provider.ToolFinished{CallID: "a", Result: provider.ToolResult{Text: "denied", IsError: true}}
	for _, events := range [][]provider.Item{
		{}, {nil}, {done}, {call}, {call, call, done}, {call, done, done}, {call, user, done}, {call, done, call, done},
	} {
		if _, err := encodeHistory(events); !errors.Is(err, ErrHistory) {
			t.Fatalf("accepted %v", events)
		}
	}
	got, err := encodeHistory([]provider.Item{user, call, done})
	if err != nil || len(got) != 3 || got[2]["output"] != "Tool error: denied" {
		t.Fatal(got, err)
	}
}

func TestRestoreRunScopedIDs(t *testing.T) {
	user := provider.UserMessage{Text: "again"}
	call := provider.ToolCall{ID: "1", Name: "lookup", Arguments: json.RawMessage("{}")}
	done := provider.ToolFinished{CallID: "1", Result: provider.ToolResult{Text: "label"}}
	items, err := encodeHistory([]provider.Item{user, call, done, user, call, done})
	if err != nil || len(items) != 6 || items[1]["call_id"] == items[4]["call_id"] || items[4]["call_id"] != items[5]["call_id"] {
		t.Fatal(items, err)
	}
}

func TestRejectForeignRequests(t *testing.T) {
	p := &Provider{account: "local"}
	req := adapter.Request{AccountID: "other", SessionID: "s", Model: "model", Input: "test"}
	if _, err := p.Run(t.Context(), req, provider.Handlers{}); err == nil {
		t.Fatal("accepted wrong account")
	}
	s := server{}
	if s.route(packet{ID: json.RawMessage("1"), Method: "item/commandExecution/requestApproval"}) {
		t.Fatal("accepted native approval")
	}
}

func TestInvalidIdlePolicy(t *testing.T) {
	for _, opts := range []Options{{IdleTimeout: -1}, {MaxIdleThreads: -1}} {
		if _, err := New(t.Context(), opts); !errors.Is(err, provider.ErrInvalidRequest) {
			t.Fatal(err)
		}
	}
}
