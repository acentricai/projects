package codex

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
)

func TestInvalidCompactionSettings(t *testing.T) {
	p := &Provider{account: "test"}
	r := request("invalid")
	for _, settings := range []provider.CompactionSettings{{CodexAutoCompactAt: -1}, {ClaudeAutoCompactWindow: 150000}} {
		r.Compaction = settings
		if _, err := p.threadParams(r); !errors.Is(err, provider.ErrInvalidRequest) {
			t.Fatal(settings, err)
		}
	}
}

// Codex compacts before a turn when the new prompt would not fit any more. The
// summary comes first, the prompt is sent once, and both count for this turn. A
// rollback returns to the conversation from before the summary.
func TestCompactBeforePrompt(t *testing.T) {
	var n atomic.Int32
	prompt := "next-prompt " + strings.Repeat("Synthetic text. ", 240)
	url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
		text := fmt.Sprint(in.Input)
		switch i := n.Add(1); i {
		case 1:
			emit(w, 11900, message("first-answer"))
		case 2, 4:
			if !strings.Contains(text, "SUMMARIZE_TAG") || strings.Contains(text, "next-prompt") || !strings.Contains(text, "first-answer") {
				t.Errorf("request %d is not a summary of the first turn", i)
			}
			emit(w, 100, message("summary-label"))
		case 3, 5:
			if strings.Count(text, "next-prompt") != 1 || !strings.Contains(text, "summary-label") {
				t.Errorf("request %d has no summary or not one prompt", i)
			}
			emit(w, 100, message("second-answer"))
		default:
			t.Error("unexpected inference")
			w.WriteHeader(400)
		}
	})
	p, err := tryFixture(t, Options{Profile: provider.Profile{Home: t.TempDir()}}, url, "-c", `compact_prompt="SUMMARIZE_TAG"`)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	ctx := t.Context()
	r := request("near")
	r.Compaction.CodexAutoCompactAt = 12000
	h := provider.Handlers{OnToolCall: adaptertest.Lookup}
	if _, err := p.Run(ctx, r, h); err != nil {
		t.Fatal(err)
	}
	r.Input = prompt
	stop := errors.New("stop")
	h.OnEvent = func(context.Context, provider.Event) error { return stop }
	if _, err := p.Run(ctx, r, h); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if err := p.Rollback(ctx, r.SessionID); err != nil {
		t.Fatal(err)
	}
	h.OnEvent = nil
	var stages []provider.CompactionStage
	h.OnCompaction = func(_ context.Context, u provider.CompactionUpdate) error {
		stages = append(stages, u.Stage)
		return nil
	}
	res, err := p.Run(ctx, r, h)
	if err != nil || res.Text != "second-answer" || n.Load() != 5 {
		t.Fatal(res, err, n.Load())
	}
	if !slices.Equal(stages, []provider.CompactionStage{provider.CompactionStarted, provider.CompactionCompleted}) {
		t.Fatal(stages)
	}
	checkUsage(t, res.Usage, 200, 100, 10)
}

// Codex also compacts between two steps of a turn. If that turn is interrupted
// later, the rollback still returns to the conversation from before the summary,
// also from a new process.
func TestRollbackAcrossCompaction(t *testing.T) {
	for _, mode := range []string{"same-worker", "restart"} {
		t.Run(mode, func(t *testing.T) {
			var n atomic.Int32
			url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
				text := fmt.Sprint(in.Input)
				switch i := n.Add(1); i {
				case 1:
					emit(w, 100, message("first-answer"))
				case 2:
					emit(w, 11900, call("before"))
				case 3:
					if !strings.Contains(text, "SUMMARIZE_TAG") {
						t.Error("no summary was requested inside the turn")
					}
					emit(w, 100, message("summary-label"))
				case 4:
					if !strings.Contains(text, "summary-label") {
						t.Error("the turn went on without the summary")
					}
					emit(w, 100, call("after"))
				case 5:
					if !strings.Contains(text, "first-answer") || strings.Contains(text, "summary-label") || strings.Contains(text, "interrupted-input") {
						t.Error("the rollback did not restore the conversation", text)
					}
					emit(w, 100, message("done"))
				default:
					t.Error("unexpected inference")
					w.WriteHeader(400)
				}
			})
			home := t.TempDir()
			open := func() *testProvider {
				p, err := tryFixture(t, Options{Profile: provider.Profile{Home: home}}, url, "-c", `compact_prompt="SUMMARIZE_TAG"`)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { p.Close() })
				return p
			}
			p := open()
			ctx := t.Context()
			r := request("within")
			r.Compaction.CodexAutoCompactAt = 12000
			stop := errors.New("interrupted")
			var compacted bool
			h := provider.Handlers{
				OnToolCall: func(_ context.Context, c provider.ToolCall) (provider.ToolResult, error) {
					if c.ID == "after" {
						return provider.ToolResult{}, stop
					}
					return provider.ToolResult{Text: strings.Repeat("Synthetic text. ", 240)}, nil
				},
				OnCompaction: func(_ context.Context, u provider.CompactionUpdate) error {
					compacted = u.Stage == provider.CompactionCompleted
					return nil
				},
			}
			if _, err := p.Run(ctx, r, h); err != nil {
				t.Fatal(err)
			}
			r.Input = "interrupted-input"
			if _, err := p.Run(ctx, r, h); !errors.Is(err, stop) || !compacted || n.Load() != 4 {
				t.Fatal(err, compacted, n.Load())
			}
			if mode == "restart" {
				p.Close()
				p = open()
			}
			report, err := p.InspectRecovery(ctx, r.SessionID)
			if err != nil || !report.CanRollback || report.CanAdopt {
				t.Fatal(err, report.NativeState, report.CanRollback)
			}
			if err := p.Rollback(ctx, r.SessionID); err != nil {
				t.Fatal(err)
			}
			r.Input = "follow"
			if res, err := p.Run(ctx, r, h); err != nil || res.Text != "done" || n.Load() != 5 {
				t.Fatal(res, err, n.Load())
			}
		})
	}
}
