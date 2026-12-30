package lifecycle

import (
	"context"
	"errors"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
	"os"
	"sync"
	"testing"
)

type anySettings struct{ adapter.Adapter }

func (anySettings) ValidateSettings(context.Context, string, provider.Settings) error { return nil }

func TestDurableConfiguration(t *testing.T) {
	dir := t.TempDir()
	open := func() *Sessions {
		m := New(provider.RuntimeOptions{}, func() error { return nil })
		t.Cleanup(func() { m.Close() })
		return NewSessions(m, anySettings{}, dir, "a", func(r adapter.Request) error { return nil }, func(id string) (provider.SessionStatus, error) {
			return provider.SessionStatus{}, provider.ErrSessionNotFound
		})
	}
	s := open()
	ctx := t.Context()
	c := provider.SessionConfig{ID: "../../test", Model: "m", Tools: []provider.Tool{{Name: "test", InputSchema: []byte(`{"type":"object"}`)}}}
	h, err := s.CreateSession(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	c.Tools[0].InputSchema[0] = 'x'
	snap, err := h.Config(ctx)
	if err != nil || snap.Revision != 1 || snap.Tools[0].InputSchema[0] != '{' {
		t.Fatal(snap, err)
	}
	stale := s.request(snap)
	a, err := s.OpenSession(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, patch := range []provider.SettingsPatch{{Persistent: new(false)}, {Reasoning: provider.ReasoningHigh}, {Verbosity: provider.VerbosityLow}} {
		wg.Go(func() {
			if err := a.UpdateSettings(ctx, patch); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if _, _, err := s.m.Begin(ctx, stale, nil); !errors.Is(err, provider.ErrConfigChanged) {
		t.Fatal(err)
	}
	for _, bad := range []provider.SettingsPatch{{Reasoning: "bad"}, {Verbosity: "bad"}, {Reasoning: "high", Persistent: new(true)}} {
		if err := a.UpdateSettings(ctx, bad); !errors.Is(err, provider.ErrInvalidRequest) {
			t.Fatal(err)
		}
	}
	if err := s.m.Close(); err != nil {
		t.Fatal(err)
	}
	if err := a.UpdateInstructions(ctx, "closed"); !errors.Is(err, provider.ErrClosed) {
		t.Fatal(err)
	}
	s = open()
	h, err = s.OpenSession(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := h.Config(ctx)
	if err != nil || cfg.Revision != 3 || cfg.Settings != (provider.Settings{Reasoning: "high", Verbosity: "low"}) {
		t.Fatal(cfg, err)
	}
	cfg.Tools[0].Name = "bad"
	if err := h.UpdateSettings(ctx, provider.SettingsPatch{Persistent: new(true)}); err != nil {
		t.Fatal(err)
	}
	cfg, err = h.Config(ctx)
	if err != nil || !cfg.Settings.Persistent || cfg.Settings.Reasoning != "" || cfg.Tools[0].Name != "test" {
		t.Fatal(cfg, err)
	}
	info, err := os.Stat(s.path(c.ID))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	if err := os.WriteFile(s.path(c.ID), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenSession(ctx, c.ID); !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal(err)
	}
	if _, err := s.CreateSession(ctx, c); !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal(err)
	}
}
