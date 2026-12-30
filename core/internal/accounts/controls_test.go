package accounts

import (
	"errors"
	"slices"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
)

func TestProviderModelControls(t *testing.T) {
	s, id, p := modelService(t)
	p.check = func(key string, x provider.Settings) error {
		if key != "other" {
			return provider.ErrModel
		}
		if x.Reasoning == provider.ReasoningMedium || x.Reasoning == provider.ReasoningHigh {
			return nil
		}
		return provider.ErrUnsupported
	}
	ctx := t.Context()
	if _, err := s.ModelControls(ctx, id, "other", nil); !errors.Is(err, ErrDenied) || p.reads.Load() != 0 {
		t.Fatal("ungranted model probed")
	}
	rule := &ModelGrant{}
	m, err := s.ModelControls(ctx, id, "other", rule)
	if err != nil || !slices.Equal(m.Reasoning, []provider.Reasoning{"medium", "high"}) || m.Persistent == nil || *m.Persistent {
		t.Fatal("incorrect controls", m, err)
	}
	rule.DisabledReasoning = []provider.Reasoning{"medium"}
	m, err = s.ModelControls(ctx, id, "other", rule)
	if err != nil || !slices.Equal(m.Reasoning, []provider.Reasoning{"high"}) || !m.RequiresReasoning {
		t.Fatal("missing grant check", m, err)
	}
	if _, err = s.ModelControls(ctx, id, "missing", rule); !errors.Is(err, provider.ErrModel) {
		t.Fatal("unexpected probe failure", err)
	}
}

func TestInitialSelection(t *testing.T) {
	s, id, _ := modelService(t)
	for _, tc := range []struct {
		disabled   []provider.Reasoning
		level      provider.Reasoning
		persistent bool
	}{
		{nil, "high", false},
		{[]provider.Reasoning{"high"}, "medium", false},
		{[]provider.Reasoning{"high", "medium"}, "low", false},
		{[]provider.Reasoning{"high", "medium", "low"}, "", true},
	} {
		got, err := s.InitialChoice(t.Context(), id, "main", Grants{id: {"main": {DisabledReasoning: tc.disabled}}})
		if err != nil || got != (Choice{Account: id, Model: "main", Reasoning: tc.level, Persistent: tc.persistent}) {
			t.Errorf("disabled %v: got %+v %v", tc.disabled, got, err)
		}
	}
	if _, err := s.InitialChoice(t.Context(), id, "main", nil); !errors.Is(err, ErrDenied) {
		t.Fatal("missing permission", err)
	}
}
