package api

import (
	"context"
	"net/http"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
)

// Limits are live. Usage is historical: even after removal of the last
// profile, these reads never open a provider or settle a receipt.
func AccountReports(db *store.DB, s *accounts.Service) Handlers {
	return Handlers{
		"GET /v1/accounts/{account}/limits": func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
			defer cancel()
			out, err := s.Limits(ctx, id.Account(r.PathValue("account")))
			reply(w, r, limitsView(out), providerProblem(err))
		},
	}
}

func limitsView(l accounts.Limits) api.Limits {
	out := api.Limits{Account: l.Account, Provider: l.Provider, Plan: l.Plan,
		CheckedAt: l.CheckedAt, Unavailable: string(l.Unavailable), OrdinaryUsageAllowed: l.OrdinaryUsageAllowed,
		ExtraUsageEnabled: l.ExtraUsageEnabled, ZeroSpendCap: l.ZeroSpendCap}
	for _, p := range l.Pools {
		out.Pools = append(out.Pools, api.LimitPool{ID: p.ID, Name: p.Name, SpendControlReached: p.SpendControlReached, ReachedType: p.ReachedType,
			Credits: (*api.CreditBalance)(p.Credits), IndividualLimit: (*api.SpendLimit)(p.IndividualLimit)})
	}
	for _, w := range l.Windows {
		out.Windows = append(out.Windows, api.LimitWindow{ID: w.ID, Kind: string(w.Kind), Label: w.Label, Group: w.Group, PoolID: w.PoolID,
			ModelPrefixes: w.ModelPrefixes, Models: w.Models, WindowMinutes: w.WindowMinutes,
			UsedPercent: w.UsedPercent, RemainingPercent: w.RemainingPercent, Exhausted: w.Exhausted,
			ResetsAt: w.ResetsAt, NeedsRefresh: w.NeedsRefresh})
	}
	return out
}
