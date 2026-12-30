package accounts

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
)

// Limits is a point-in-time observation. An absent control is unknown.
// A full window alone says nothing about other pools or paid overage.
type Limits struct {
	Account              id.Account
	Provider             string
	Plan                 string
	CheckedAt            time.Time
	Unavailable          provider.LimitUnavailable
	OrdinaryUsageAllowed *bool
	ExtraUsageEnabled    *bool
	ZeroSpendCap         bool
	Pools                []LimitPool
	Windows              []LimitWindow
}

// LimitPool includes controls for loop. Tools must never show them.
type LimitPool = provider.LimitPool

type LimitWindow struct {
	ID               string
	Kind             provider.LimitKind
	Label            string
	Group            string
	PoolID           string
	ModelPrefixes    []string
	Models           []string
	WindowMinutes    int
	UsedPercent      float64
	RemainingPercent float64
	Exhausted        bool
	ResetsAt         time.Time
	NeedsRefresh     bool
}

// Limits reads the owner view directly, independently of model discovery.
func (s *Service) Limits(ctx context.Context, account id.Account) (Limits, error) {
	return s.readLimits(ctx, account, nil)
}

// PreviewLimits requires a currently selectable model. Leave model empty to
// include every eligible model on this account. Only trusted callers supply grants.
// The result retains spend limits and their reset times for wait decisions.
// Project tools must omit the pools and billing controls entirely.
func (s *Service) PreviewLimits(ctx context.Context, account id.Account, grants Grants, model string) (Limits, error) {
	rules := grants[account]
	if ok, err := checkRules(rules); err != nil {
		return Limits{}, err
	} else if !ok || model != "" && rules[model] == nil {
		return Limits{}, ErrDenied
	}
	if model != "" {
		rules = map[string]*ModelGrant{model: rules[model]}
	}
	return s.readLimits(ctx, account, rules)
}

func (s *Service) readLimits(ctx context.Context, account id.Account, rules map[string]*ModelGrant) (Limits, error) {
	var out Limits
	err := s.with(ctx, account, func(ctx context.Context, p provider.Provider) error {
		var models []Model
		if rules != nil {
			rows, err := p.Models(ctx)
			if err != nil {
				return err
			}
			models = filterModels(rows, func(model string) *ModelGrant { return rules[model] })
			if len(models) == 0 {
				return provider.ErrModel
			}
		}
		raw, err := p.Limits(ctx)
		if err != nil {
			return err
		}
		var a Account
		if err := s.db.Read(ctx, func(tx *store.Tx) (err error) { a, err = Get(tx, account); return err }); err != nil {
			return err
		}
		if raw.AccountID != string(account) || raw.Provider != a.Provider {
			return provider.ErrIsolation
		}
		if raw.CheckedAt.IsZero() {
			return provider.ErrProtocol
		}
		out = limitView(raw, models)
		return nil
	})
	return out, err
}

// A nil model list is reserved for the owner. In previews, replace known
// family prefixes with concrete allowed IDs and keep unscoped windows unscoped.
func limitView(raw provider.Limits, models []Model) Limits {
	out := Limits{
		Account: id.Account(raw.AccountID), Provider: raw.Provider, CheckedAt: raw.CheckedAt,
		Unavailable: raw.Unavailable, Windows: []LimitWindow{},
		OrdinaryUsageAllowed: raw.OrdinaryUsageAllowed, ExtraUsageEnabled: raw.ExtraUsageEnabled, ZeroSpendCap: raw.ZeroSpendCap,
	}
	if models == nil {
		out.Plan = raw.Plan
	}
	for _, w := range raw.Windows {
		window := LimitWindow{ID: w.ID, Kind: w.Kind, Label: w.Label, Group: w.Group, PoolID: w.PoolID,
			WindowMinutes: w.WindowMinutes, UsedPercent: w.UsedPercent, RemainingPercent: w.RemainingPercent(),
			Exhausted: w.Exhausted(raw.CheckedAt), ResetsAt: w.ResetsAt,
			NeedsRefresh: !w.ResetsAt.IsZero() && !raw.CheckedAt.Before(w.ResetsAt)}
		if models == nil {
			window.ModelPrefixes = w.ModelPrefixes
		} else if len(w.ModelPrefixes) > 0 {
			for _, m := range models {
				id := strings.ToLower(m.ID)
				if slices.ContainsFunc(w.ModelPrefixes, func(prefix string) bool { return strings.HasPrefix(id, prefix) }) {
					window.Models = append(window.Models, m.ID)
				}
			}
			if len(window.Models) == 0 {
				continue
			}
		}
		out.Windows = append(out.Windows, window)
	}
	if len(out.Windows) == 0 && len(raw.Windows) > 0 {
		out.Unavailable = "no_matching_windows"
	}
	for _, p := range raw.Pools {
		if models != nil {
			if !slices.ContainsFunc(out.Windows, func(w LimitWindow) bool { return w.PoolID == p.ID }) {
				continue
			}
			p.Name, p.Credits = "", nil
		}
		out.Pools = append(out.Pools, p)
	}
	return out
}
