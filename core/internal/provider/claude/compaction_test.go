package claude

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
)

func TestInvalidCompactionSettings(t *testing.T) {
	for _, settings := range []provider.CompactionSettings{{CodexAutoCompactAt: 1000}, {ClaudeAutoCompactWindow: 99999}, {ClaudeAutoCompactWindow: 1 << 53}} {
		if err := validateTarget(adapter.Request{Compaction: settings}); !errors.Is(err, provider.ErrInvalidRequest) {
			t.Fatal(settings, err)
		}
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
	if _, err := p.Run(t.Context(), r, provider.Handlers{OnToolCall: adaptertest.Lookup}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		r.Input = strings.Repeat("more ", 30000)
		if _, err := p.Run(t.Context(), r, provider.Handlers{OnToolCall: adaptertest.Lookup}); err != nil {
			t.Fatal(err)
		}
	}
	r.Input = "second"
	var updates []provider.CompactionUpdate
	res, err := p.Run(t.Context(), r, provider.Handlers{OnToolCall: adaptertest.Lookup, OnCompaction: func(_ context.Context, u provider.CompactionUpdate) error { updates = append(updates, u); return nil }})
	if err != nil || len(updates) != 2 || updates[0].Stage != provider.CompactionStarted || updates[1].Stage != provider.CompactionCompleted || res.Text != "final" || res.FinalSequence != 1 || n.Load() != 5 || res.Usage == nil || *res.Usage.InputTokens != 90 || res.Usage.CacheWriteTokens == nil || *res.Usage.CacheWriteTokens != 10 || *res.Usage.OutputTokens != 30 {
		t.Fatalf("result %+v updates %+v calls %d err %v", res, updates, n.Load(), err)
	}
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
	res, err := p.Run(t.Context(), r, provider.Handlers{OnToolCall: adaptertest.Lookup, OnCompaction: func(_ context.Context, u provider.CompactionUpdate) error { last = u.Stage; return nil }})
	if err != nil || res.Text != "done" || last != provider.CompactionSkipped {
		t.Fatal(last, res, err)
	}
}

// The failed turn crossed an automatic compact boundary. Rollback must
// branch before both the summary and the uncommitted tool call.
func TestRollbackAcrossAutomaticCompact(t *testing.T) {
	url, calls := endpointWithUsage(t, func(i int, w wire) string {
		switch i {
		case 4:
			return "<summary>interrupted-summary</summary>"
		case 5:
			return lookup
		default:
			return "committed-answer"
		}
	}, 3, 130000)
	p := openFixture(t, Options{Profile: provider.Profile{Home: t.TempDir(), AccountID: "demo"}}, url)
	ctx := t.Context()
	r := example("recover-auto", "initial")
	r.Compaction.ClaudeAutoCompactWindow = 150000
	for i := 0; i < 3; i++ {
		if _, err := p.Run(ctx, r, provider.Handlers{OnToolCall: adaptertest.Lookup}); err != nil {
			t.Fatal(err)
		}
		r.Input = strings.Repeat("more ", 30000)
	}
	r.Input = "interrupted-input"
	stop := errors.New("interrupted")
	var compacted bool
	_, err := p.Run(ctx, r, provider.Handlers{
		OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
			return provider.ToolResult{}, stop
		},
		OnCompaction: func(_ context.Context, u provider.CompactionUpdate) error {
			compacted = u.Stage == provider.CompactionCompleted
			return nil
		},
	})
	if !errors.Is(err, stop) || !compacted || calls.Load() != 5 {
		t.Fatal(err, compacted, calls.Load())
	}
	report, err := p.InspectRecovery(ctx, r.SessionID)
	if err != nil || !report.CanRollback || report.CanAdopt || report.NativeState == provider.NativeRunAbsent {
		t.Fatal(err, report.NativeState, report.CanRollback)
	}
	if err := p.Rollback(ctx, r.SessionID); err != nil {
		t.Fatal(err)
	}
	status, err := p.SessionStatus(ctx, r.SessionID)
	if err != nil || status.State != provider.SessionIdle || status.Interrupted != nil || calls.Load() != 5 {
		t.Fatal(err, status.State, calls.Load())
	}
}
