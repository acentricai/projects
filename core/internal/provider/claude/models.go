package claude

import (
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
		SupportsEffort                                 *bool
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
		rows = append(rows, row)
	}
	return catalog.Build("claude", rows), nil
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
