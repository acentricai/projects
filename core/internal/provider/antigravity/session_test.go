package antigravity

import (
	"context"
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
)

func TestSessionSettings(t *testing.T) {
	ctx := t.Context()
	start := fixture(t)
	p := start()
	r := fixtureRequest("run")
	c := provider.SessionConfig{ID: r.SessionID, Model: r.Model, Instructions: r.Instructions, Tools: r.Tools}
	s, err := p.CreateSession(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.CreateSession(ctx, c); !errors.Is(err, provider.ErrSessionExists) {
		t.Fatal(err)
	}
	if st, err := s.Status(ctx); err != nil || st.State != provider.SessionIdle || st.LastCommitted != nil {
		t.Fatal(st, err)
	}
	if err := s.UpdateSettings(ctx, provider.SettingsPatch{Verbosity: provider.VerbosityHigh}); !errors.Is(err, provider.ErrUnsupported) {
		t.Fatal(err)
	}
	if err := s.UpdateSettings(ctx, provider.SettingsPatch{Reasoning: provider.ReasoningHigh}); err != nil {
		t.Fatal(err)
	}
	fail := errors.New("injected")
	handlers := provider.Handlers{OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
		if c.ID == "t1" {
			if err := s.UpdateSettings(ctx, provider.SettingsPatch{Reasoning: provider.ReasoningMedium}); err != nil {
				return provider.ToolResult{}, err
			}
		}
		return provider.ToolResult{Text: c.ID, IsError: c.ID == "t2"}, nil
	}}
	if _, err := p.Run(ctx, r, handlers); !errors.Is(err, provider.ErrConfigChanged) {
		t.Fatal("caller bypass", err)
	}
	first, err := s.Run(ctx, provider.RunRequest{Input: "managed high"}, handlers)
	if err != nil {
		t.Fatal(err)
	}
	if first.EffectiveSettings == nil || first.EffectiveSettings.Reasoning != "high" || first.Settings.Reasoning != "high" || first.ConfigRevision != 2 {
		t.Fatalf("first: %+v evidence: %+v", first, first.EffectiveSettings)
	}
	if err := s.UpdateInstructions(ctx, "custom v2"); err != nil {
		t.Fatal(err)
	}
	handlers.OnEvent = func(ctx context.Context, e provider.Event) error {
		if _, ok := e.Item.(provider.ToolFinished); ok {
			if err := s.UpdateSettings(ctx, provider.SettingsPatch{Reasoning: provider.ReasoningHigh}); err != nil {
				return err
			}
			return fail
		}
		return nil
	}
	if _, err := s.Run(ctx, provider.RunRequest{Input: "managed medium"}, handlers); !errors.Is(err, fail) || !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal(err)
	}
	p.Close()
	p = start()
	s, err = p.OpenSession(ctx, r.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.Status(ctx)
	if err != nil || st.Interrupted == nil || st.Interrupted.Settings.Reasoning != provider.ReasoningMedium || st.Interrupted.ConfigRevision != 4 || st.LastCommitted.ConfigRevision != 2 {
		t.Fatal(st, err)
	}
	if err := s.UpdateSettings(ctx, provider.SettingsPatch{Reasoning: provider.ReasoningLow}); !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal(err)
	}
	if err := s.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	cfg, err := s.Config(ctx)
	if err != nil || cfg.Revision != 5 || cfg.Settings.Reasoning != provider.ReasoningHigh || cfg.Instructions != "custom v2" {
		t.Fatal(cfg, err)
	}
	handlers.OnEvent = nil
	if _, err := s.Run(ctx, provider.RunRequest{Input: "resume"}, handlers); err != nil {
		t.Fatal(err)
	}
}

func TestPreflightAndRejection(t *testing.T) {
	ctx := t.Context()
	p := fixture(t)()
	if err := p.ValidateSettings(ctx, "selected", provider.Settings{Reasoning: "high"}); err != nil {
		t.Fatal(err)
	}
	cfg := provider.SessionConfig{ID: "invalid", Model: "selected", Settings: provider.Settings{Reasoning: provider.ReasoningMax}}
	if _, err := p.CreateSession(ctx, cfg); !errors.Is(err, provider.ErrUnsupported) {
		t.Fatal(err)
	}
	if _, err := p.OpenSession(ctx, cfg.ID); !errors.Is(err, provider.ErrSessionNotFound) {
		t.Fatal("invalid config persisted", err)
	}
	cfg.Settings = provider.Settings{}
	s, err := p.CreateSession(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.UpdateSettings(ctx, provider.SettingsPatch{Reasoning: "max"}); !errors.Is(err, provider.ErrUnsupported) {
		t.Fatal(err)
	}
	if c, err := s.Config(ctx); err != nil || c.Revision != 1 || c.Settings.Reasoning != "" {
		t.Fatal("invalid patch persisted")
	}
}

func TestToolDiscovery(t *testing.T) {
	p := fixture(t)()
	for _, tc := range []struct {
		name, fields string
		ok           bool
	}{
		{"missing", `"properties":{}`, false},
		{"null", `"properties":{"key":null}`, false},
		{"closed", `"additionalProperties":false`, false},
		{"reserved", `"properties":{"toolSummary":{}},"additionalProperties":true`, false},
		{"declared", `"properties":{"key":{}}`, true},
		{"open", `"additionalProperties":true`, true},
		{"schema", `"additionalProperties":{"type":"string"}`, true},
		{"composed", `"allOf":[{"properties":{"key":{}}}]`, true},
		{"reference", `"$ref":"#/$defs/input","$defs":{"input":{"properties":{"key":{}}}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := fixtureRequest("test")
			r.Tools[0].InputSchema = []byte(`{"type":"object","required":["key"],` + tc.fields + `}`)
			_, err := p.CreateSession(t.Context(), provider.SessionConfig{ID: tc.name, Model: r.Model, Tools: r.Tools})
			if tc.ok {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, provider.ErrInvalidRequest) {
				t.Fatal("wrong preflight result", err)
			}
			if _, err := p.OpenSession(t.Context(), tc.name); !errors.Is(err, provider.ErrSessionNotFound) {
				t.Fatal("invalid tool persisted", err)
			}
		})
	}
}
