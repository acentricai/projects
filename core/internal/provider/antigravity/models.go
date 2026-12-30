package antigravity

import (
	"context"

	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/catalog"
	"github.com/acentricai/projects/core/internal/provider/internal/lifecycle"
)

func (p *Provider) Models(ctx context.Context) (provider.Catalog, error) {
	return lifecycle.Models(ctx, p.sessions.Manager, func(ctx context.Context) (provider.Catalog, error) {
		if _, err := p.Account(ctx); err != nil {
			return nil, err
		}
		// The optional variant probe can only enrich existing ACP rows.
		probe, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		variants := make(chan []byte, 1)
		go func() {
			out, err := p.command(probe, "models").Output()
			if err != nil {
				out = nil
			}
			variants <- out
		}()
		s, err := p.probe(ctx, "")
		if err != nil {
			cancel()
			<-variants
			return nil, err
		}
		return s.models(<-variants)
	})
}

type choice struct {
	Value, Name, Description string
	Options                  []choice
}

func flatten(options []choice) []choice {
	var out []choice
	for _, o := range options {
		if o.Options == nil {
			out = append(out, o)
		} else {
			out = append(out, flatten(o.Options)...)
		}
	}
	return out
}

func (o option) category() string {
	switch o.ID {
	case "model", "speed", "thought_level":
		return o.ID
	}
	return o.Category
}

func (s setup) models(variants []byte) (provider.Catalog, error) {
	var active string
	var rows []provider.Model
	var caps provider.ModelCapabilities
	for _, o := range s.ConfigOptions {
		if o.ID == "" {
			continue
		}
		def, _ := o.DefaultValue.(string)
		switch o.category() {
		case "model":
			if o.Type != "select" || o.Options == nil {
				return nil, ErrProtocol
			}
			active, _ = o.CurrentValue.(string)
			rows = []provider.Model{}
			for _, item := range flatten(o.Options) {
				rows = append(rows, provider.Model{ID: item.Value, Name: item.Name, Description: item.Description, IsDefault: def == item.Value})
			}
		case "thought_level":
			if o.Type == "select" && o.Options != nil {
				caps.Reasoning.Levels = []provider.Reasoning{}
				for _, v := range flatten(o.Options) {
					caps.Reasoning.Levels = append(caps.Reasoning.Levels, provider.Reasoning(v.Value))
				}
				caps.Reasoning.Default = provider.Reasoning(def)
			}
		}
	}
	if rows == nil {
		return nil, ErrProtocol
	}
	for i := range rows {
		if rows[i].ID == active {
			rows[i].Capabilities = caps
		}
	}
	addVariants(rows, variants)
	return catalog.Build("antigravity", rows), nil
}

// agy models prints "<variant ID>\t<label>" in an unstable order. Only
// recognize known suffixes on exact ACP IDs. Bare selectable IDs, including
// IDs that happen to end in "-high", are never evidence of a variant.
func addVariants(entries []provider.Model, out []byte) {
	if len(out) == 0 {
		return
	}
	ids := make(map[string]bool)
	for line := range strings.Lines(string(out)) {
		id, label, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if ok && strings.TrimSpace(label) != "" {
			ids[id] = true
		}
	}
	for _, m := range entries {
		delete(ids, m.ID)
	}
	for i := range entries {
		m := &entries[i]
		if m.Capabilities.Reasoning.Levels != nil {
			continue
		}
		for _, level := range []provider.Reasoning{provider.ReasoningLow, provider.ReasoningMedium, provider.ReasoningHigh, provider.ReasoningXHigh, provider.ReasoningMax} {
			if ids[m.ID+"-"+string(level)] {
				m.Capabilities.Reasoning.Levels = append(m.Capabilities.Reasoning.Levels, level)
			}
		}
	}
}

func (p *Provider) probe(ctx context.Context, model string) (setup, error) {
	var s setup
	err := p.withClient(ctx, nil, nil, func(c *client, _ bool) error {
		if err := c.call("session/new", obj{"cwd": p.work, "mcpServers": []any{}}, &s); err != nil {
			return err
		}
		if s.SessionID == "" {
			return ErrProtocol
		}
		if model != "" {
			if err := c.configure(&s, model, nil); err != nil {
				_ = c.closeSession(s.SessionID)
				return err
			}
		}
		return c.closeSession(s.SessionID)
	})
	return s, err
}

// ValidateSettings queries the selected model's own controls. CLI variant
// hints are insufficient for dispatch, especially for inactive models.
func (p *Provider) ValidateSettings(ctx context.Context, id string, x provider.Settings) error {
	if err := x.Validate(); err != nil {
		return err
	}
	if id == "" {
		return provider.ErrModel
	}
	if x.Persistent || x.Verbosity != "" && x.Verbosity != provider.VerbosityDefault {
		return provider.ErrUnsupported
	}
	m, err := lifecycle.Selection(ctx, p.sessions.Manager, id, func(ctx context.Context) (provider.Model, error) {
		if _, err := p.Account(ctx); err != nil {
			return provider.Model{}, err
		}
		s, err := p.probe(ctx, id)
		if err != nil {
			return provider.Model{}, err
		}
		ms, err := s.models(nil)
		if err != nil {
			return provider.Model{}, err
		}
		m, ok := ms.Find(id)
		if !ok {
			return provider.Model{}, provider.ErrModel
		}
		return m, nil
	})
	if err != nil {
		return err
	}
	return m.ValidateSettings(x)
}
