package accounts

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
)

type catalogProvider struct {
	testProvider
	rows  provider.Catalog
	reads atomic.Int32
	check func(string, provider.Settings) error
}

// Models shares its slices, to catch a borrower that changes them.
func (p *catalogProvider) Models(context.Context) (provider.Catalog, error) {
	p.reads.Add(1)
	return p.rows, nil
}

func (p *catalogProvider) ValidateSettings(_ context.Context, id string, x provider.Settings) error {
	if p.check != nil {
		return p.check(id, x)
	}
	m, ok := p.rows.Find(id)
	if !ok {
		return provider.ErrModel
	}
	return m.ValidateSettings(x)
}

func modelService(t *testing.T) (*Service, id.Account, *catalogProvider) {
	t.Helper()
	p := &catalogProvider{rows: provider.Catalog{
		{Provider: "test", ID: "main", Name: "Main", IsDefault: true, Capabilities: provider.ModelCapabilities{
			Reasoning:  provider.ReasoningCapabilities{Levels: []provider.Reasoning{"low", "medium", "high"}, Default: "medium"},
			Persistent: provider.PersistentCapabilities{Supported: new(true)},
			Output:     provider.OutputCapabilities{SupportsVerbosity: new(true)},
		}},
		{Provider: "test", ID: "other", Name: "Other"},
	}}
	s, id := newAccounts(t, func(context.Context, provider.Profile) (provider.Provider, error) { return p, nil })
	p.info = provider.Account{ID: string(id), Provider: "test"}
	return s, id, p
}

var owner = Owner{Project: "pr-1", Member: "mb-1", Agent: "ag-1"}

func (s *Service) checked(t *testing.T, c Choice, g Grants) (out Choice, err error) {
	preview, previewErr := s.ValidateChoice(t.Context(), c, g)
	err = s.WithSelection(t.Context(), owner, c, g, func(_ context.Context, l Sessions) error { out = l.Choice(); return nil })
	if preview != out || (previewErr == nil) != (err == nil) {
		t.Fatalf("preview %v, %v differs from lease %v, %v", preview, previewErr, out, err)
	}
	return out, err
}

func TestModelGrants(t *testing.T) {
	s, id, p := modelService(t)
	ctx := t.Context()
	unrestricted := Grants{id: {"main": {}, "other": {}}}
	restricted := Grants{id: {"main": {DisabledReasoning: []provider.Reasoning{"medium", "high"}, DisablePersistent: true}}}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			rows, err := s.Choices(ctx, id, restricted)
			if err != nil || len(rows) != 1 {
				t.Error("wrong restricted list", rows, err)
				return
			}
			m := rows[0]
			if m.ID != "main" || !m.IsDefault || !slices.Equal(m.Reasoning, []provider.Reasoning{"low"}) || m.DefaultReasoning != "" || !m.RequiresReasoning || m.Persistent == nil || *m.Persistent {
				t.Error("disabled settings are offered", m)
			}
		})
		wg.Go(func() {
			rows, err := s.Choices(ctx, id, unrestricted)
			if err != nil || len(rows) != 2 {
				t.Error("wrong unrestricted list", rows, err)
				return
			}
			m := rows[0]
			if m.DefaultReasoning != "medium" || !*m.Persistent || len(m.Reasoning) != 3 {
				t.Error("another grant leaked in", m)
			}
			m.Reasoning[0] = "max"
			*m.Persistent = false
			if rows[1].Reasoning != nil || rows[1].Persistent != nil {
				t.Error("unknown became unsupported")
			}
		})
	}
	wg.Wait()
	if p.rows[0].Capabilities.Reasoning.Levels[0] != "low" || !*p.rows[0].Capabilities.Persistent.Supported {
		t.Fatal("the list of the provider was changed")
	}
	c := Choice{Account: id, Model: "main", Reasoning: "high"}
	if got, err := s.checked(t, c, unrestricted); err != nil || got != c {
		t.Fatal("allowed choice refused", got, err)
	}
	// A choice that was checked before is not a permission.
	reads := p.reads.Load()
	for _, g := range []Grants{nil, {}, {"someone-else": {"main": {}}}, {id: {"main": nil}}, {id: {"other": {}}}, restricted} {
		if _, err := s.checked(t, c, g); !errors.Is(err, ErrDenied) {
			t.Fatal("used a removed grant", err)
		}
	}
	if rows, err := s.Choices(ctx, id, nil); err != nil || len(rows) != 0 || reads != p.reads.Load() {
		t.Fatal("asked the provider for something that is not allowed")
	}
}

func TestModelSettings(t *testing.T) {
	s, id, p := modelService(t)
	for _, tc := range []struct {
		name string
		rule ModelGrant
		c    Choice
		want error
	}{
		{"persistent with fixed effort", ModelGrant{}, Choice{Reasoning: "low", Persistent: true}, ErrInvalid},
		{"malformed effort", ModelGrant{}, Choice{Reasoning: "extreme"}, ErrInvalid},
		{"malformed restriction", ModelGrant{DisabledReasoning: []provider.Reasoning{"default"}}, Choice{}, ErrInvalid},
		{"no persistence", ModelGrant{DisablePersistent: true}, Choice{Persistent: true}, ErrDenied},
		{"no high", ModelGrant{DisabledReasoning: []provider.Reasoning{"high"}}, Choice{Reasoning: "high"}, ErrDenied},
		{"implicit denied default", ModelGrant{DisabledReasoning: []provider.Reasoning{"medium"}}, Choice{}, ErrEffortRequired},
		{"explicit denied default", ModelGrant{DisabledReasoning: []provider.Reasoning{"medium"}}, Choice{Reasoning: "default"}, ErrEffortRequired},
		{"unsupported", ModelGrant{}, Choice{Reasoning: "max"}, provider.ErrUnsupported},
	} {
		tc.c.Account, tc.c.Model = id, "main"
		if _, err := s.checked(t, tc.c, Grants{id: {"main": &tc.rule}}); !errors.Is(err, tc.want) {
			t.Errorf("%s: want %v, got %v", tc.name, tc.want, err)
		}
	}
	main := Choice{Account: id, Model: "main"}
	g := Grants{id: {"main": {DisabledReasoning: []provider.Reasoning{"high"}}}}
	if got, err := s.checked(t, main, g); err != nil || got.Reasoning != "medium" {
		t.Fatal("the allowed default was not filled in", got, err)
	}
	persistent := main
	persistent.Persistent = true
	if got, err := s.checked(t, persistent, g); err != nil || got != persistent {
		t.Fatal("persistent conflicts with the default", got, err)
	}
	g[id]["main"].DisabledReasoning = []provider.Reasoning{"low", "medium", "high"}
	g[id]["main"].DisablePersistent = true
	if rows, err := s.Choices(t.Context(), id, g); err != nil || len(rows) != 0 {
		t.Fatal("offered a model without any allowed setting")
	}
	if _, err := s.checked(t, main, g); !errors.Is(err, provider.ErrUnsupported) {
		t.Fatal(err)
	}
	p.rows[0].Capabilities.Reasoning.Default = ""
	g[id]["main"].DisabledReasoning = []provider.Reasoning{"high"}
	if _, err := s.checked(t, main, g); !errors.Is(err, ErrEffortRequired) {
		t.Fatal("an unknown default got around the grant", err)
	}
	p.rows = p.rows[1:]
	main.Reasoning = "low"
	if _, err := s.checked(t, main, g); !errors.Is(err, provider.ErrModel) {
		t.Fatal("accepted a model that is gone", err)
	}
}

func TestModelNativeValidation(t *testing.T) {
	s, id, p := modelService(t)
	g := Grants{id: {"other": {}}}
	c := Choice{Account: id, Model: "other", Reasoning: "low"}
	// The list says nothing about this model, but selecting it does.
	p.check = func(id string, x provider.Settings) error {
		if id != "other" || x != (provider.Settings{Reasoning: "low"}) {
			t.Error("wrong settings", id, x)
		}
		return nil
	}
	if _, err := s.checked(t, c, g); err != nil {
		t.Fatal(err)
	}
	p.check = func(string, provider.Settings) error { return provider.ErrUnsupported }
	if _, err := s.checked(t, c, g); !errors.Is(err, provider.ErrUnsupported) {
		t.Fatal("an earlier answer was reused", err)
	}
}
