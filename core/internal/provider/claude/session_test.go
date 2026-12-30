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

func TestSessionSettings(t *testing.T) {
	start, n := fixture(t, func(i int, w wire) string {
		if (w.OutputConfig.Effort == "high") != (i >= 3) || strings.Contains(string(w.System), "updated rules") != (i >= 3) {
			t.Errorf("step %d: %s, %s", i, w.OutputConfig.Effort, w.System)
		}
		if i == 1 {
			return lookup
		}
		if !strings.Contains(string(w.Messages), "test-marker") {
			t.Error("lost tool history")
		}
		return "ok"
	})
	p := start()
	ctx := t.Context()
	r := example("managed", "run")
	s, err := p.CreateSession(ctx, provider.SessionConfig{ID: r.SessionID, Model: r.Model, Tools: r.Tools, Instructions: r.Instructions, Settings: provider.Settings{Reasoning: provider.ReasoningLow}})
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.Run(ctx, provider.RunRequest{Input: r.Input}, provider.Handlers{OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
		return provider.ToolResult{Text: "test-marker"}, s.UpdateSettings(ctx, provider.SettingsPatch{Reasoning: provider.ReasoningHigh})
	}})
	if err != nil {
		t.Fatal(err)
	}
	if first.EffectiveSettings == nil || first.EffectiveSettings.Speed != provider.SpeedStandard || first.Settings.Reasoning != provider.ReasoningLow || first.ConfigRevision != 1 {
		t.Fatalf("first: %+v, evidence: %+v", first, first.EffectiveSettings)
	}
	p.Close()
	p = start()
	s, err = p.OpenSession(ctx, r.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateInstructions(ctx, r.Instructions+" updated rules"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateCompaction(ctx, provider.CompactionSettings{ClaudeAutoCompactWindow: 150000}); err != nil {
		t.Fatal(err)
	}
	result, err := s.Run(ctx, provider.RunRequest{Input: "continue"}, provider.Handlers{OnToolCall: testkit.Lookup})
	if err != nil || result.Context == nil || result.Context.WindowTokens != 150000 || n.Load() != 3 {
		t.Fatal(result, err, n.Load())
	}
}

func TestPremiumValidation(t *testing.T) {
	ctx := t.Context()
	const fable = "claude-fable-5-2"
	url, calls := modelEndpoint(t, func(i int, req wire) string {
		if (i <= 2) != (req.Speed == "fast") {
			t.Errorf("unexpected speed %q on request %d", req.Speed, i)
		}
		return "ok"
	}, 0, 34, fable, func(i int) string {
		if i == 2 {
			return "standard"
		}
		return ""
	})
	p := openFixture(t, Options{Profile: provider.Profile{Home: t.TempDir(), AccountID: "demo"}}, url)
	c := provider.SessionConfig{ID: "premium", Model: model, Instructions: "Follow the application instructions."}
	s, err := p.CreateSession(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.UpdateSettings(ctx, provider.SettingsPatch{Speed: provider.SpeedFast}); !errors.Is(err, provider.ErrUnsupported) {
		t.Fatalf("unadvertised fast: %v", err)
	}
	if saved, err := s.Config(ctx); err != nil || saved.Revision != 1 || saved.Settings.Speed != "" || calls.Load() != 0 {
		t.Fatal("rejection changed config or sent inference")
	}
	c.ID = "opt-in"
	c.Model = fable
	c.Settings.Speed = provider.SpeedFast
	s, err = p.CreateSession(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []provider.Speed{provider.SpeedFast, provider.SpeedFast, provider.SpeedStandard} {
		if want == provider.SpeedStandard {
			if err = s.UpdateSettings(ctx, provider.SettingsPatch{Speed: want}); err != nil {
				t.Fatal(err)
			}
		}
		res, err := s.Run(ctx, provider.RunRequest{Input: "hello"}, provider.Handlers{})
		effective := want
		if i == 1 {
			effective = provider.SpeedStandard
		}
		if err != nil || res.EffectiveSettings == nil || res.EffectiveSettings.Speed != effective || res.EffectiveSettings.SpeedChanged != (i == 1) || res.Settings.Speed != want {
			t.Fatalf("requested %s, observed %+v: %v", want, res.EffectiveSettings, err)
		}
	}
	if calls.Load() != 3 {
		t.Fatal("wrong request count", calls.Load())
	}
}
