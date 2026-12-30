//go:build e2e

package codex

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
)

func TestSubscriptionCatalogMigration(t *testing.T) {
	home := t.TempDir()
	ctx := t.Context()
	respond := func(w http.ResponseWriter, r *http.Request, in inference) {
		checkLookupOnly(t, in)
		emit(w, 100, message("ok"))
	}
	p := fixtureAt(t, home, respond)
	req := request("old")
	handlers := provider.Handlers{OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
		t.Error("unexpected tool request")
		return provider.ToolResult{}, provider.ErrIsolation
	}}
	if _, err := p.Run(ctx, req, handlers); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	// Recreate the exact 7A on-disk policy around this native conversation.
	old := configuration(p.profile.catalog)
	p.profile.state.Policy = digest(append(bytes.Clone(old), p.profile.models...))
	if err := p.profile.save(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), old, 0600); err != nil {
		t.Fatal(err)
	}
	p = fixtureAt(t, home, respond)
	ms, err := p.Models(ctx)
	if err != nil || len(ms) == 0 {
		t.Fatalf("discovery: %v", err)
	}
	for _, m := range ms {
		if !supported(m.ID) {
			t.Fatalf("untested %s", m.ID)
		}
		t.Log(m.ID, m.Capabilities.Reasoning.Levels, m.Capabilities.Speed.Modes)
	}
	m, ok := ms.Find("gpt-6.3-astra")
	caps := m.Capabilities
	if !ok || !slices.Contains(caps.Reasoning.Levels, provider.ReasoningHigh) ||
		!slices.Contains(caps.Speed.Modes, provider.SpeedFast) ||
		caps.Persistent.Supported == nil || !*caps.Persistent.Supported {
		t.Fatal("execution catalog masked discovery")
	}
	if _, err := p.Run(ctx, req, handlers); err != nil {
		t.Fatal(err)
	}
}
