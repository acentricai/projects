package accounts

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
)

// ModelControls reads one concrete model live, including settings the provider
// does not list until selection. Pass an empty rule for owner discovery.
func (s *Service) ModelControls(ctx context.Context, k id.Account, model string, rule *ModelGrant) (Model, error) {
	if rule == nil {
		return Model{}, ErrDenied
	}
	if err := rule.validate(); err != nil {
		return Model{}, err
	}
	var out Model
	err := s.with(ctx, k, func(ctx context.Context, p provider.Provider) error {
		var err error
		out, err = rule.model(ctx, p, model, true)
		return err
	})
	return out, err
}

func (g *ModelGrant) model(ctx context.Context, p provider.Provider, key string, probe bool) (Model, error) {
	rows, err := p.Models(ctx)
	if err != nil {
		return Model{}, err
	}
	i := slices.IndexFunc(rows, func(row provider.Model) bool { return key != "" && modelID(row) == key })
	if i < 0 {
		return Model{}, provider.ErrModel
	}
	row := rows[i]
	if probe {
		if err := controls(ctx, p, key, &row.Capabilities); err != nil {
			return Model{}, err
		}
	}
	m := g.filter(row, key)
	if !m.usable() {
		return Model{}, provider.ErrUnsupported
	}
	return m, nil
}

// Inactive Antigravity rows can have unknown reasoning. Concurrent checks
// share the adapter's temporary selection. None of them submits a prompt.
func controls(ctx context.Context, p provider.Provider, model string, c *provider.ModelCapabilities) error {
	if c.Persistent.Supported == nil {
		err := p.ValidateSettings(ctx, model, provider.Settings{Persistent: true})
		if err != nil && !errors.Is(err, provider.ErrUnsupported) {
			return err
		}
		c.Persistent.Supported = new(err == nil)
	}
	r := &c.Reasoning
	if r.Levels != nil || r.Supported != nil && !*r.Supported {
		return nil
	}
	levels := []provider.Reasoning{provider.ReasoningLow, provider.ReasoningMedium, provider.ReasoningHigh, provider.ReasoningXHigh, provider.ReasoningMax}
	results := make([]error, len(levels))
	var wg sync.WaitGroup
	for i, level := range levels {
		wg.Go(func() { results[i] = p.ValidateSettings(ctx, model, provider.Settings{Reasoning: level}) })
	}
	wg.Wait()
	r.Levels = []provider.Reasoning{}
	for i, err := range results {
		if errors.Is(err, provider.ErrUnsupported) {
			continue
		}
		if err != nil {
			return err
		}
		r.Levels = append(r.Levels, levels[i])
	}
	return nil
}

// InitialChoice checks a grant and selects settings for a new assignment.
// Prefer High, then an allowed provider default. Only fall back to another
// effort or Persistent when the default cannot safely be used.
func (s *Service) InitialChoice(ctx context.Context, k id.Account, model string, g Grants) (Choice, error) {
	c, rule, err := g.check(Choice{Account: k, Model: model})
	if err != nil {
		return Choice{}, err
	}
	err = s.with(ctx, k, func(ctx context.Context, p provider.Provider) error {
		m, err := rule.model(ctx, p, model, true)
		if err != nil {
			return err
		}
		c = m.Initial(k)
		return p.ValidateSettings(ctx, model, c.settings())
	})
	if err != nil {
		return Choice{}, err
	}
	return c, nil
}

// Initial is the proposed assignment for this already-filtered model. It
// is not authority to run it: use WithSelection with current grants.
func (m Model) Initial(k id.Account) Choice {
	c := Choice{Account: k, Model: m.ID}
	switch {
	case slices.Contains(m.Reasoning, provider.ReasoningHigh):
		c.Reasoning = provider.ReasoningHigh
	case !m.RequiresReasoning:
		c.Reasoning = m.DefaultReasoning
	case len(m.Reasoning) > 0:
		c.Reasoning = m.Reasoning[0]
	case m.Persistent != nil && *m.Persistent:
		c.Persistent = true
	}
	return c
}
