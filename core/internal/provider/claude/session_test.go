package claude

import (
	"context"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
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
	if e := first.EffectiveSettings; e != nil && e.Reasoning != provider.ReasoningLow || first.Settings.Reasoning != provider.ReasoningLow || first.ConfigRevision != 1 {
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
	result, err := s.Run(ctx, provider.RunRequest{Input: "continue"}, provider.Handlers{OnToolCall: adaptertest.Lookup})
	if err != nil || result.Context == nil || result.Context.WindowTokens != 150000 || n.Load() != 3 {
		t.Fatal(result, err, n.Load())
	}
}

func TestSettingsCrash(t *testing.T) {
	url, _ := fixtureEndpoint(t, func(int, wire) string { return lookup })
	adaptertest.SettingsCrash(t, example("managed", "run"), url, func(t *testing.T, home, url string) adaptertest.Provider {
		return openFixture(t, Options{Profile: provider.Profile{Home: home, AccountID: "demo"}}, url)
	})
}
