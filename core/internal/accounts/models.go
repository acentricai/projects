package accounts

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
)

var (
	ErrInvalid        = problem.Invalid.Errorf("invalid choice of a model or its settings")
	ErrDenied         = problem.Denied.Errorf("the project may not use this model or setting")
	ErrEffortRequired = problem.Invalid.Errorf("choose one of the allowed reasoning levels")
)

// Choice is the account, model and settings of an agent, always complete.
type Choice struct {
	Account    id.Account         `json:"account"`
	Model      string             `json:"model"`
	Reasoning  provider.Reasoning `json:"reasoning,omitempty"` // Empty is the default of the provider.
	Persistent bool               `json:"persistent,omitempty"`
}

func (c Choice) settings() provider.Settings {
	return provider.Settings{Reasoning: c.Reasoning, Persistent: c.Persistent}
}

// Grants says which models may be used, by account and concrete model ID. What is
// absent or null is not allowed.
type Grants map[id.Account]map[string]*ModelGrant

// ModelGrant allows a model, except for some settings.
type ModelGrant struct {
	DisabledReasoning []provider.Reasoning `json:"disabled_reasoning,omitempty"`
	DisablePersistent bool                 `json:"disable_persistent,omitempty"`
}

// Validate checks the form of grants from outside. Empty grants allow nothing.
func (g Grants) Validate() error {
	for account, rules := range g {
		if account == "" {
			return ErrInvalid
		}
		if _, err := checkRules(rules); err != nil {
			return err
		}
	}
	return nil
}

func checkRules(rules map[string]*ModelGrant) (some bool, err error) {
	for model, rule := range rules {
		if rule == nil {
			continue
		}
		if model == "" || rule.validate() != nil {
			return false, ErrInvalid
		}
		some = true
	}
	return some, nil
}

func (g *ModelGrant) validate() error {
	for _, level := range g.DisabledReasoning {
		if level == "" || level == provider.ReasoningDefault || (provider.Settings{Reasoning: level}).Validate() != nil {
			return ErrInvalid
		}
	}
	return nil
}

// check compares a choice with the grants, without asking the provider.
func (g Grants) check(c Choice) (Choice, *ModelGrant, error) {
	if c.Model == "" || c.settings().Validate() != nil {
		return c, nil, ErrInvalid
	}
	rule := g[c.Account][c.Model]
	if rule == nil {
		return c, nil, ErrDenied
	}
	if err := rule.validate(); err != nil {
		return c, nil, err
	}
	if c.Reasoning == provider.ReasoningDefault {
		c.Reasoning = ""
	}
	if rule.DisablePersistent && c.Persistent || slices.Contains(rule.DisabledReasoning, c.Reasoning) {
		return c, nil, ErrDenied
	}
	return c, rule, nil
}

// Allows says whether the grants leave a choice possible. The provider may still refuse it.
func (g Grants) Allows(c Choice) bool {
	_, _, err := g.check(c)
	return err == nil
}

// SameRule says whether two grants of a model allow the same.
func SameRule(a, b *ModelGrant) bool {
	return a != nil && b != nil && a.DisablePersistent == b.DisablePersistent && slices.Equal(a.DisabledReasoning, b.DisabledReasoning)
}

// resolve compares a choice with what the provider offers now.
func (g *ModelGrant) resolve(ctx context.Context, p provider.Provider, c Choice) (Choice, error) {
	m, err := g.model(ctx, p, c.Model, false)
	if err != nil {
		return c, err
	}
	if !c.Persistent && c.Reasoning == "" && len(g.DisabledReasoning) > 0 {
		if m.RequiresReasoning {
			return c, ErrEffortRequired
		}
		c.Reasoning = m.DefaultReasoning
	}
	// Some providers only reveal the controls of a model when it is selected.
	if err := p.ValidateSettings(ctx, c.Model, c.settings()); err != nil {
		return c, err
	}
	return c, ctx.Err()
}

// ValidateChoice checks a proposed assignment before its owner exists. The
// returned choice includes any required default. This is not a reservation:
// check the grants again when saving, and use WithSelection for every turn.
func (s *Service) ValidateChoice(ctx context.Context, c Choice, g Grants) (Choice, error) {
	var resolved Choice
	err := s.withChoice(ctx, c, g, func(_ context.Context, _ provider.Provider, checked Choice) error {
		resolved = checked
		return nil
	})
	return resolved, err
}

func (s *Service) withChoice(ctx context.Context, c Choice, g Grants, use func(context.Context, provider.Provider, Choice) error) error {
	c, rule, err := g.check(c)
	if err != nil {
		return err
	}
	return s.with(ctx, c.Account, func(ctx context.Context, p provider.Provider) error {
		c, err := rule.resolve(ctx, p, c)
		if err != nil {
			return err
		}
		return use(ctx, p, c)
	})
}

// Model is a model that may be chosen, with the settings that may be. A nil slice
// or pointer means unknown. An empty slice means that there is no choice.
type Model struct {
	ID                string
	Aliases           []string // Only for display. Grants use the ID.
	Name              string
	Description       string
	IsDefault         bool
	Reasoning         []provider.Reasoning
	DefaultReasoning  provider.Reasoning
	RequiresReasoning bool // The default is unknown or not allowed.
	Persistent        *bool
}

// Models lists all models of an account, for the owner.
func (s *Service) Models(ctx context.Context, account id.Account) (out []Model, err error) {
	err = s.with(ctx, account, func(ctx context.Context, p provider.Provider) error {
		rows, err := p.Models(ctx)
		out = filterModels(rows, func(string) *ModelGrant { return &ModelGrant{} })
		return err
	})
	return out, err
}

// Choices lists what the grants allow. It asks nobody if that is nothing.
func (s *Service) Choices(ctx context.Context, account id.Account, g Grants) (out []Model, err error) {
	rules := g[account]
	if some, err := checkRules(rules); err != nil || !some {
		return nil, err
	}
	err = s.with(ctx, account, func(ctx context.Context, p provider.Provider) error {
		rows, err := p.Models(ctx)
		out = filterModels(rows, func(model string) *ModelGrant { return rules[model] })
		return err
	})
	return out, err
}

func filterModels(rows provider.Catalog, rule func(string) *ModelGrant) (out []Model) {
	seen := map[string]int{}
	for _, row := range rows {
		id := modelID(row)
		g := rule(id)
		if id == "" || g == nil {
			continue
		}
		// The first row of a model counts, as in the provider. Later ones are aliases.
		i, found := seen[id]
		if !found {
			i = -1
			if m := g.filter(row, id); m.usable() {
				i = len(out)
				out = append(out, m)
			}
			seen[id] = i
		}
		if i < 0 {
			continue
		}
		out[i].IsDefault = out[i].IsDefault || row.IsDefault
		if row.ID != id {
			out[i].Aliases = append(out[i].Aliases, row.ID)
		}
	}
	return out
}

func (g *ModelGrant) filter(row provider.Model, id string) Model {
	c := row.Capabilities
	m := Model{ID: id, Name: row.Name, Description: row.Description, IsDefault: row.IsDefault, Reasoning: slices.Clone(c.Reasoning.Levels)}
	if c.Reasoning.Supported != nil && !*c.Reasoning.Supported {
		m.Reasoning = []provider.Reasoning{}
	}
	// A disabled level must not remain in use as an unnamed default. If the
	// provider names no allowed default, the choice must be explicit.
	if len(g.DisabledReasoning) > 0 && (m.Reasoning == nil || len(m.Reasoning) > 0) {
		m.Reasoning = slices.DeleteFunc(m.Reasoning, func(v provider.Reasoning) bool { return slices.Contains(g.DisabledReasoning, v) })
		m.RequiresReasoning = !slices.Contains(m.Reasoning, c.Reasoning.Default)
	}
	if slices.Contains(m.Reasoning, c.Reasoning.Default) {
		m.DefaultReasoning = c.Reasoning.Default
	}
	if g.DisablePersistent {
		m.Persistent = new(false)
	} else if c.Persistent.Supported != nil {
		m.Persistent = new(*c.Persistent.Supported)
	}
	return m
}

// usable reports whether any setting is left to run the model with.
func (m Model) usable() bool {
	return !m.RequiresReasoning || m.Reasoning == nil || len(m.Reasoning) > 0 || m.Persistent != nil && *m.Persistent
}

func modelID(m provider.Model) string {
	id := cmp.Or(m.ResolvedID, m.ID)
	// Claude treats other IDs as aliases that move to newer models.
	if m.Provider == "claude" && !strings.HasPrefix(id, "claude-") {
		return ""
	}
	return id
}
