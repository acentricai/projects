package antigravity

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/cliprobe"
	"github.com/acentricai/projects/core/internal/provider/internal/lifecycle"
	"github.com/acentricai/projects/core/internal/provider/internal/limits"
)

// Limits reads the selected CLI profile's subscription pools. The SDK gives
// each connection a private HOME and holds its lock through the entire probe.
func (p *Provider) Limits(ctx context.Context) (provider.Limits, error) {
	return lifecycle.Limits(ctx, p.sessions.Manager, func(ctx context.Context) (provider.Limits, error) {
		a, err := p.Account(ctx)
		if err != nil {
			return provider.Limits{}, err
		}
		cmd := p.command(ctx, "usage", "--json")
		out, diagnostic, err := cliprobe.Run(ctx, cmd)
		if err != nil {
			if ctx.Err() != nil {
				return provider.Limits{}, ctx.Err()
			}
			if _, ok := errors.AsType[*exec.ExitError](err); !ok {
				return provider.Limits{}, err
			}
			switch {
			case strings.Contains(strings.ToLower(diagnostic), "please sign in"):
				return provider.Limits{}, provider.ErrNotSignedIn
			case strings.Contains(diagnostic, `unexpected argument "usage"`):
				report := limits.Snapshot(a)
				report.Unavailable = provider.LimitsUnsupported
				return report, nil
			default:
				return provider.Limits{}, fmt.Errorf("antigravity: usage command failed: %w", provider.ErrLimitsUnavailable)
			}
		}
		return parseLimits(out, a)
	})
}

type bucket struct {
	ID, Name, Window string
	Remaining        *float64 `json:"remaining_fraction"`
	Reset            string   `json:"reset_time"`
}

func parseLimits(out []byte, a provider.Account) (provider.Limits, error) {
	var doc struct {
		Status  string
		Command struct {
			Name string
			Data struct {
				Groups []struct {
					Name    string
					Buckets []bucket
				}
			}
		}
	}
	if json.Unmarshal(out, &doc) != nil || doc.Status != "SUCCESS" || doc.Command.Name != "usage" || doc.Command.Data.Groups == nil {
		return provider.Limits{}, fmt.Errorf("antigravity: %w: usage report", provider.ErrProtocol)
	}
	report := limits.Snapshot(a)
	for _, g := range doc.Command.Data.Groups {
		for _, b := range g.Buckets {
			if b.Remaining == nil || strings.TrimSpace(b.ID) == "" {
				continue
			}
			group := pool(g.Name, b.ID)
			remaining := limits.Percent(100 * *b.Remaining)
			w := provider.LimitWindow{ID: b.ID, Group: group, UsedPercent: 100 - remaining, ResetsAt: limits.Reset(b.Reset)}
			switch group {
			case "Gemini":
				w.ModelPrefixes = []string{"gemini-"}
			case "Claude and GPT":
				w.ModelPrefixes = []string{"claude-", "gpt-"}
			}
			switch b.Window {
			case "5h":
				w.Kind, w.Label, w.WindowMinutes = provider.LimitSession, "Session", limits.SessionMinutes
			case "weekly":
				w.Kind, w.Label, w.WindowMinutes = provider.LimitWeekly, "Weekly", limits.WeekMinutes
			default:
				w.Kind = provider.LimitOther
				w.Label = group + " " + cmp.Or(strings.TrimSpace(b.Name), strings.TrimSpace(b.Window), "quota")
			}
			if group != "Gemini" && w.Kind != provider.LimitOther {
				w.Label = group + " " + string(w.Kind)
			}
			report.Windows = append(report.Windows, w)
		}
	}
	if len(report.Windows) == 0 {
		report.Unavailable = provider.LimitsNotReported
	}
	slices.SortStableFunc(report.Windows, func(a, b provider.LimitWindow) int {
		return cmp.Or(cmp.Compare(poolRank(a.Group), poolRank(b.Group)), cmp.Compare(a.Group, b.Group),
			cmp.Compare(windowRank(a.Kind), windowRank(b.Kind)), cmp.Compare(a.ID, b.ID))
	})
	return report, nil
}

func pool(name, id string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "gemini", "gemini models":
		return "Gemini"
	case "claude and gpt", "claude and gpt models":
		return "Claude and GPT"
	case "":
		if strings.HasPrefix(id, "gemini-") {
			return "Gemini"
		}
		if strings.HasPrefix(id, "3p-") {
			return "Claude and GPT"
		}
		return "Antigravity"
	}
	return strings.TrimSpace(name)
}

func poolRank(group string) int {
	switch group {
	case "Gemini":
		return 0
	case "Claude and GPT":
		return 1
	}
	return 2
}

func windowRank(kind provider.LimitKind) int {
	switch kind {
	case provider.LimitSession:
		return 0
	case provider.LimitWeekly:
		return 1
	}
	return 2
}
