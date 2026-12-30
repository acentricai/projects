//go:build e2e

package claude

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/testkit"
)

func TestInvalidCompactionSettings(t *testing.T) {
	for _, settings := range []provider.CompactionSettings{{CodexAutoCompactAt: 1000}, {ClaudeAutoCompactWindow: 99999}, {ClaudeAutoCompactWindow: 1 << 53}} {
		if err := validateTarget(provider.Request{Compaction: settings}); !errors.Is(err, provider.ErrInvalidRequest) {
			t.Fatal(settings, err)
		}
	}
}

func TestManualCompact(t *testing.T) {
	home := t.TempDir()
	url, n := endpointWithUsage(t, func(i int, w wire) string {
		switch i {
		case 1:
			return "first"
		case 2:
			return "<summary>summary-label</summary>"
		case 3:
			if !strings.Contains(string(w.Messages), "summary-label") || len(w.Tools) != 1 || w.Tools[0].Name != "mcp__app__lookup" {
				t.Error("missing summary or tools")
			}
			return lookup
		case 4:
			return "after"
		default:
			t.Error("extra inference")
			return "unexpected"
		}
	}, 1, 1500)
	start := func() *Provider {
		return openFixture(t, Options{Profile: provider.Profile{Home: home, AccountID: "demo"}}, url)
	}
	p := start()
	ctx := t.Context()
	r := example("manual", "initial")
	r.RunID = "one"
	r.Compaction.ClaudeAutoCompactWindow = 150000
	first := testkit.Record(t, p, r, testkit.Lookup)
	s, _ := p.SessionStatus(ctx, r.SessionID)
	if c := s.LastCommitted.Context; c == nil || c.WindowTokens != 150000 || c.AutoCompactAt == nil {
		t.Fatal("window", c)
	}
	r.Input, r.RunID = "", ""
	req := provider.CompactRequest{Config: r, OperationID: "manual"}
	result, err := p.Compact(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Usage == nil || *result.Usage.InputTokens != 45 || result.Usage.CacheWriteTokens == nil || *result.Usage.CacheWriteTokens != 5 || *result.Usage.OutputTokens != 15 || result.Context == nil {
		t.Fatal(result)
	}
	p.Close()
	p = start()
	r.Input = "next"
	if _, err := p.PrepareReturn(ctx, r, provider.History{Turns: []provider.HistoryTurn{first}}, provider.HandoffOptions{}); err != nil {
		t.Fatal(err)
	}
	res, err := p.Run(ctx, r, provider.Handlers{OnToolCall: testkit.Lookup})
	if err != nil || res.Text != "after" || n.Load() != 4 {
		t.Fatal(res, err)
	}
}

func TestAutomaticCompact(t *testing.T) {
	url, n := endpointWithUsage(t, func(i int, w wire) string {
		if i == 1 {
			return "first"
		}
		if strings.Contains(string(w.Messages), "<summary>") || len(w.Tools) == 0 {
			return "<summary>summary-label</summary>"
		}
		return "final"
	}, 3, 130000)
	p := openFixture(t, Options{Profile: provider.Profile{Home: t.TempDir(), AccountID: "demo"}}, url)
	r := example("auto", "initial")
	r.Compaction.ClaudeAutoCompactWindow = 150000
	if _, err := p.Run(t.Context(), r, provider.Handlers{OnToolCall: testkit.Lookup}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		r.Input = strings.Repeat("more ", 30000)
		if _, err := p.Run(t.Context(), r, provider.Handlers{OnToolCall: testkit.Lookup}); err != nil {
			t.Fatal(err)
		}
	}
	r.Input = "second"
	var updates []provider.CompactionUpdate
	res, err := p.Run(t.Context(), r, provider.Handlers{OnToolCall: testkit.Lookup, OnCompaction: func(_ context.Context, u provider.CompactionUpdate) error { updates = append(updates, u); return nil }})
	if err != nil || len(updates) != 2 || updates[0].Stage != provider.CompactionStarted || updates[1].Stage != provider.CompactionCompleted || updates[1].Trigger != provider.CompactionAutomatic || res.Text != "final" || res.FinalSequence != 1 || n.Load() != 5 || res.Usage == nil || *res.Usage.InputTokens != 90 || res.Usage.CacheWriteTokens == nil || *res.Usage.CacheWriteTokens != 10 || *res.Usage.OutputTokens != 30 {
		t.Fatalf("result %+v updates %+v calls %d err %v", res, updates, n.Load(), err)
	}
}

func TestCompactRecovery(t *testing.T) {
	open, _ := fixture(t, func(i int, w wire) string {
		if i == 1 {
			return "first"
		}
		if len(w.Tools) == 0 {
			return "<summary>summary-label</summary>"
		}
		if !strings.Contains(string(w.Messages), "summary-label") {
			t.Error("summary lost")
		}
		if strings.Contains(string(w.Messages), "after switch") && (!strings.Contains(string(w.Messages), "previous answer") || strings.Contains(string(w.Messages), "interrupt next turn")) {
			t.Error("invalid suffix")
		}
		return "after"
	})
	r := example("recovery", "original")
	r.RunID = "one"
	r.Compaction.ClaudeAutoCompactWindow = 150000
	testkit.CompactRecovery(t, func() provider.Provider { return open() }, r)
}

func TestSkippedAutoCompact(t *testing.T) {
	url, _ := endpointWithUsage(t, func(i int, _ wire) string {
		if i == 1 {
			return lookup
		}
		return "done"
	}, 1, 130000)
	p := openFixture(t, Options{Profile: provider.Profile{Home: t.TempDir(), AccountID: "demo"}}, url)
	r := example("skip", "initial")
	r.Compaction.ClaudeAutoCompactWindow = 150000
	var last provider.CompactionStage
	res, err := p.Run(t.Context(), r, provider.Handlers{OnToolCall: testkit.Lookup, OnCompaction: func(_ context.Context, u provider.CompactionUpdate) error { last = u.Stage; return nil }})
	if err != nil || res.Text != "done" || last != provider.CompactionSkipped {
		t.Fatal(last, res, err)
	}
}

func TestCompactCrash(t *testing.T) {
	url, _ := fixtureEndpoint(t, func(_ int, w wire) string {
		if len(w.Tools) == 0 {
			return "<summary>summary-label</summary>"
		}
		text := string(w.Messages)
		if strings.Contains(text, "check-after") != strings.Contains(text, "summary-label") {
			t.Error("wrong resumed position")
		}
		return "answer"
	})
	r := example("crash", "original")
	r.RunID = "one"
	testkit.CompactCrash(t, r, url, func(home, url string) provider.Provider {
		return openFixture(t, Options{Profile: provider.Profile{Home: home, AccountID: r.AccountID}}, url)
	})
}
