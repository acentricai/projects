package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"unicode"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/cliprobe"
	"github.com/acentricai/projects/core/internal/provider/internal/lifecycle"
	"github.com/acentricai/projects/core/internal/provider/internal/limits"
)

// Limits reads plan windows through the Agent SDK without sending a prompt.
func (p *Provider) Limits(ctx context.Context) (provider.Limits, error) {
	return lifecycle.Limits(ctx, p.sessions.Manager, func(ctx context.Context) (provider.Limits, error) {
		a, err := p.Account(ctx)
		if err != nil {
			return provider.Limits{}, err
		}
		out, _, err := cliprobe.Run(ctx, p.probeCommand(ctx, "limits"))
		if err != nil {
			if _, ok := errors.AsType[*exec.ExitError](err); ok {
				return provider.Limits{}, fmt.Errorf("claude: usage probe failed: %w", provider.ErrLimitsUnavailable)
			}
			return provider.Limits{}, err
		}
		return parseLimits(out, a)
	})
}

type planWindow struct {
	Name        string `json:"display_name"`
	Utilization *float64
	Reset       string `json:"resets_at"`
}
type money struct {
	Amount   *float64 `json:"amount_minor"`
	Currency string
	Exponent *int
}

type rateLimits struct {
	Session *planWindow  `json:"five_hour"`
	Week    *planWindow  `json:"seven_day"`
	OAuth   *planWindow  `json:"seven_day_oauth_apps"`
	Opus    *planWindow  `json:"seven_day_opus"`
	Sonnet  *planWindow  `json:"seven_day_sonnet"`
	Scoped  []planWindow `json:"model_scoped"`
	Spend   struct {
		Enabled     *bool
		Used, Limit money
	}
	Extra struct {
		Enabled     *bool    `json:"is_enabled"`
		Limit       *float64 `json:"monthly_limit"`
		Used        *float64 `json:"used_credits"`
		Utilization *float64
	} `json:"extra_usage"`
}

func parseLimits(out []byte, a provider.Account) (provider.Limits, error) {
	var doc struct {
		Available *bool       `json:"rate_limits_available"`
		Plan      string      `json:"subscription_type"`
		Rates     *rateLimits `json:"rate_limits"`
	}
	if json.Unmarshal(out, &doc) != nil || doc.Available == nil {
		return provider.Limits{}, fmt.Errorf("claude: %w: usage report", provider.ErrProtocol)
	}
	report := limits.Snapshot(a)
	if doc.Plan != "" {
		report.Plan = doc.Plan
	}
	if !*doc.Available {
		report.Unavailable = provider.LimitsUnsupported
		return report, nil
	}
	r := doc.Rates
	if r == nil {
		report.Unavailable = provider.LimitsNotReported
		return report, nil
	}
	seen := map[string]bool{}
	add := func(id, label, group string, w *planWindow) {
		if w == nil || w.Utilization == nil || seen[id] {
			return
		}
		seen[id] = true
		win := provider.LimitWindow{ID: id, Label: label, Group: group, UsedPercent: limits.Percent(*w.Utilization), ResetsAt: limits.Reset(w.Reset), Kind: provider.LimitWeekly, WindowMinutes: limits.WeekMinutes}
		if id == "five_hour" {
			win.Kind, win.WindowMinutes = provider.LimitSession, limits.SessionMinutes
		} else if group != "" && id != "seven_day_oauth_apps" {
			family := strings.TrimPrefix(strings.ReplaceAll(strings.TrimPrefix(id, "seven_day_"), "_", "-"), "claude-")
			win.ModelPrefixes = []string{"claude-" + family, family}
		}
		report.Windows = append(report.Windows, win)
	}
	add("five_hour", "Session", "", r.Session)
	add("seven_day", "Weekly", "", r.Week)
	add("seven_day_oauth_apps", "OAuth apps", "OAuth apps", r.OAuth)
	for _, w := range r.Scoped {
		label := strings.TrimSpace(w.Name)
		slug := strings.Join(strings.FieldsFunc(strings.ToLower(label), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), "_")
		if slug != "" {
			add("seven_day_"+slug, label, label, &w)
		}
	}
	add("seven_day_opus", "Opus", "Opus", r.Opus)
	add("seven_day_sonnet", "Sonnet", "Sonnet", r.Sonnet)
	report.ExtraUsageEnabled = r.Extra.Enabled
	if r.Spend.Enabled != nil {
		report.ExtraUsageEnabled = r.Spend.Enabled
	}
	report.ZeroSpendCap = enabled(r.Extra.Enabled) && r.Extra.Limit != nil && *r.Extra.Limit == 0
	if enabled(r.Spend.Enabled) && r.Spend.Limit.Amount != nil {
		report.ZeroSpendCap = *r.Spend.Limit.Amount == 0
	}
	if percent, ok := r.spendPercent(); ok && !report.ZeroSpendCap {
		report.Windows = append(report.Windows, provider.LimitWindow{ID: "monthly_spend", Label: "Monthly spend", Kind: provider.LimitMonthly, UsedPercent: limits.Percent(percent)})
	}
	if len(report.Windows) == 0 {
		report.Unavailable = provider.LimitsNotReported
	}
	return report, nil
}

// Only divide minor-unit amounts of the same currency and scale. Older
// runtimes report credits or just a utilization percentage.
func (r *rateLimits) spendPercent() (float64, bool) {
	u, l := r.Spend.Used, r.Spend.Limit
	if enabled(r.Spend.Enabled) && strings.TrimSpace(u.Currency) != "" && u.Currency == l.Currency && u.Exponent != nil && l.Exponent != nil && *u.Exponent == *l.Exponent &&
		u.Amount != nil && l.Amount != nil && *u.Amount >= 0 && *l.Amount > 0 {
		return *u.Amount / *l.Amount * 100, true
	}
	e := r.Extra
	if enabled(e.Enabled) {
		if e.Used != nil && e.Limit != nil && *e.Used >= 0 && *e.Limit > 0 {
			return *e.Used / *e.Limit * 100, true
		}
		if e.Utilization != nil && *e.Utilization >= 0 {
			return *e.Utilization, true
		}
	}
	return 0, false
}

func enabled(b *bool) bool { return b != nil && *b }
