package codex

import (
	"context"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/catalog"
	"github.com/acentricai/projects/core/internal/provider/internal/lifecycle"
)

type nativeModel struct {
	Model, DisplayName, Description string
	Hidden, IsDefault               bool
	SupportedReasoningEfforts       []struct{ ReasoningEffort provider.Reasoning }
	DefaultReasoningEffort          provider.Reasoning
}

func (p *Provider) Models(ctx context.Context) (provider.Catalog, error) {
	return lifecycle.Models(ctx, p.runtime, func(ctx context.Context) (out provider.Catalog, err error) {
		s, err := p.checkout(ctx, "")
		if err != nil {
			return nil, err
		}
		defer p.checkin("", s, &err)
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
	return row
}

// ValidateSettings uses the visible account catalog, never the execution-only
// thread overrides.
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
