package codex

import (
	"context"
	"slices"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/catalog"
	"github.com/acentricai/projects/core/internal/provider/internal/lifecycle"
)

type nativeModel struct {
	Model, DisplayName, Description string
	Hidden, IsDefault               bool
	SupportedReasoningEfforts       []struct{ ReasoningEffort provider.Reasoning }
	DefaultReasoningEffort          provider.Reasoning
	ServiceTiers                    []struct{ ID, Description string }
	AdditionalSpeedTiers            []string
	DefaultServiceTier              string
}

func (p *Provider) Models(ctx context.Context) (provider.Catalog, error) {
	return lifecycle.Models(ctx, p.runtime, func(ctx context.Context) (provider.Catalog, error) {
		s, err := p.checkout(ctx, "")
		if err != nil {
			return nil, err
		}
		defer p.checkin("", s)
		if _, err = p.readAccount(ctx, s.srv); err != nil {
			return nil, err
		}
		return listModels(ctx, s.srv)
	})
}

func listModels(ctx context.Context, s *server) (provider.Catalog, error) {
	var rows []provider.Model
	params := obj{"includeHidden": false}
	seen := map[string]bool{}
	for {
		var page struct {
			Data       []nativeModel
			NextCursor string
		}
		if err := s.call(ctx, "model/list", params, &page); err != nil {
			return nil, err
		}
		if page.Data == nil || seen[page.NextCursor] {
			return nil, ErrProtocol
		}
		for _, m := range page.Data {
			if !m.Hidden && supported(m.Model) {
				rows = append(rows, m.selection())
			}
		}
		if page.NextCursor == "" {
			break
		}
		seen[page.NextCursor] = true
		params["cursor"] = page.NextCursor
	}
	return catalog.Build("codex", rows), nil
}

func (m nativeModel) selection() provider.Model {
	row := provider.Model{ID: m.Model, Name: m.DisplayName, Description: m.Description, IsDefault: m.IsDefault}
	c := &row.Capabilities
	// Verbosity is controlled by the pinned thread configuration.
	c.Output = provider.OutputCapabilities{SupportsVerbosity: new(true), DefaultVerbosity: provider.VerbosityLow}
	c.Reasoning.Default = m.DefaultReasoningEffort
	if m.SupportedReasoningEfforts != nil {
		c.Persistent.Supported = new(false)
		c.Reasoning.Levels = []provider.Reasoning{}
		for _, v := range m.SupportedReasoningEfforts {
			if v.ReasoningEffort == "persistent" && m.Model == "gpt-6.3-astra" {
				c.Persistent.Supported = new(true)
			}
			c.Reasoning.Levels = append(c.Reasoning.Levels, v.ReasoningEffort)
		}
	}
	if m.ServiceTiers != nil || m.AdditionalSpeedTiers != nil {
		c.Speed.Modes = []provider.Speed{provider.SpeedStandard}
		fast := slices.Contains(m.AdditionalSpeedTiers, "priority") || slices.Contains(m.AdditionalSpeedTiers, "fast")
		for _, t := range m.ServiceTiers {
			if t.ID == "fast" || t.ID == "priority" {
				fast = true
			}
		}
		if fast {
			c.Speed.Modes = append(c.Speed.Modes, provider.SpeedFast)
			c.Speed.Descriptions = map[provider.Speed]string{provider.SpeedFast: fastUsage(m.Model)}
		}
		switch m.DefaultServiceTier {
		case "default", "standard":
			c.Speed.Default = provider.SpeedStandard
		case "fast", "priority":
			c.Speed.Default = provider.SpeedFast
		}
	}
	return row
}

// December 2026 reference hints from https://learn.chatgpt.com/docs/pricing
// Promotions and purchased credits can change the rate.
func fastUsage(model string) string {
	switch model {
	case "gpt-6.3-astra", "gpt-6.2-astra", "gpt-6.2-sol":
		return "Usually 2× standard usage or credits."
	case "gpt-6.1-sol", "gpt-6.1-terra", "gpt-6-astra", "gpt-6-sol", "gpt-6-luna":
		return "Usually 2.5× included usage or 2× credits."
	}
	return "Can use more of your plan allowance or credits."
}

// ValidateSettings uses the visible account catalog, never the execution-only
// thread overrides. A premium mode needs a positive advertised choice.
func (p *Provider) ValidateSettings(ctx context.Context, id string, x provider.Settings) error {
	if err := x.Validate(); err != nil {
		return err
	}
	ms, err := p.Models(ctx)
	if err != nil {
		return err
	}
	return validateSelection(ms, id, x)
}

func validateSelection(ms provider.Catalog, id string, x provider.Settings) error {
	m, ok := ms.Find(id)
	if !ok {
		return provider.ErrModel
	}
	return m.ValidateSettings(x)
}
