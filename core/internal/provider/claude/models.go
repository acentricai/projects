package claude

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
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
		cmd := p.probeCommand(ctx, "models")
		out, err := cmd.Output()
		if err != nil {
			return nil, ErrWorkerLost
		}
		return parseModels(out)
	})
}

func (p *Provider) probeCommand(ctx context.Context, operation string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, p.node, filepath.Join(filepath.Dir(p.host), "models.mjs"), p.cli, operation)
	cmd.Dir, cmd.Env, cmd.WaitDelay = p.work(), p.env, 2*time.Second
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	return cmd
}

func parseModels(out []byte) (provider.Catalog, error) {
	var models []struct {
		Value, ResolvedModel, DisplayName, Description string
		SupportsEffort, SupportsFastMode               *bool
		SupportedEffortLevels                          []provider.Reasoning
		IsDefault, Hidden                              bool
	}
	if json.Unmarshal(out, &models) != nil || models == nil {
		return nil, provider.ErrProtocol
	}
	var rows []provider.Model
	for _, m := range models {
		if m.Hidden {
			continue
		}
		row := provider.Model{ID: m.Value, ResolvedID: m.ResolvedModel, Name: m.DisplayName, Description: m.Description, IsDefault: m.IsDefault}
		caps := &row.Capabilities
		caps.Reasoning = provider.ReasoningCapabilities{Supported: m.SupportsEffort, Levels: m.SupportedEffortLevels}
		if m.SupportsFastMode != nil {
			caps.Speed.Modes = []provider.Speed{provider.SpeedStandard}
			if *m.SupportsFastMode {
				caps.Speed.Modes = append(caps.Speed.Modes, provider.SpeedFast)
				caps.Speed.Descriptions = map[provider.Speed]string{provider.SpeedFast: fastUsage(cmp.Or(m.ResolvedModel, m.Value))}
			}
		}
		rows = append(rows, row)
	}
	return catalog.Build("claude", rows), nil
}

// Claude subscriptions draw Fast usage directly from credits. Quote the
// token rate only for models with published standard and Fast prices.
// https://code.claude.com/docs/en/fast-mode#understand-the-cost-tradeoff
func fastUsage(model string) string {
	switch model {
	case "claude-opus-5-5", "claude-opus-5", "claude-fable-5-2":
		return "2× standard token price, billed to usage credits only."
	default:
		return "Billed to usage credits even with included usage left."
	}
}

// ValidateSettings accepts either the native alias or the saved concrete ID.
func (p *Provider) ValidateSettings(ctx context.Context, id string, x provider.Settings) error {
	if err := x.Validate(); err != nil {
		return err
	}
	ms, err := p.Models(ctx)
	if err != nil {
		return err
	}
	for _, m := range ms {
		if m.ID == id || id != "" && m.ResolvedID == id {
			return m.ValidateSettings(x)
		}
	}
	return provider.ErrModel
}
