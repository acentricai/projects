package api

import (
	"context"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// Limits are live. Usage is historical: even after removal of the last
// profile, these reads never open a provider or settle a receipt.
func AccountReports(db *store.DB, s *accounts.Service) Handlers {
	usage := func(w http.ResponseWriter, r *http.Request) {
		k, err := id.Parse[id.Account](r.PathValue("account"))
		if err != nil {
			fail(w, r, err)
			return
		}
		session := r.PathValue("session")
		var totals accounts.Totals
		err = db.Read(r.Context(), func(tx *store.Tx) (err error) {
			if session == "" {
				totals, err = accounts.AccountUsage(tx, k)
			} else {
				if strings.TrimSpace(session) == "" || strings.ContainsRune(session, 0) || !utf8.ValidString(session) {
					return problem.Invalid.Errorf("invalid session")
				}
				totals, err = accounts.SessionUsage(tx, k, session)
			}
			return err
		})
		reply(w, r, usageView(totals), err)
	}
	return Handlers{
		"GET /v1/accounts/{account}/limits": func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
			defer cancel()
			out, err := s.Limits(ctx, id.Account(r.PathValue("account")))
			reply(w, r, limitsView(out), providerProblem(err))
		},
		"POST /v1/accounts/{account}/limits/preview": func(w http.ResponseWriter, r *http.Request) {
			var in api.PreviewLimits
			if err := decode(w, r, &in); err != nil {
				fail(w, r, err)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
			defer cancel()
			out, err := s.PreviewLimits(ctx, id.Account(r.PathValue("account")), accountGrants(in.Grants), in.Model)
			// The internal preview retains spend controls for wait decisions. A
			// project preview never exposes them.
			out.Pools = nil
			out.OrdinaryUsageAllowed, out.ExtraUsageEnabled, out.ZeroSpendCap = nil, nil, false
			for i := range out.Windows {
				out.Windows[i].PoolID = ""
			}
			reply(w, r, limitsView(out), providerProblem(err))
		},
		"GET /v1/accounts/{account}/usage":                    usage,
		"GET /v1/accounts/{account}/sessions/{session}/usage": usage,
		"GET /v1/members/{member}/usage": func(w http.ResponseWriter, r *http.Request) {
			member, err := id.Parse[id.Member](r.PathValue("member"))
			if err != nil {
				fail(w, r, err)
				return
			}
			var out api.MemberUsage
			err = db.Read(r.Context(), func(tx *store.Tx) error {
				total, shares, err := accounts.MemberUsage(tx, member)
				if err != nil {
					return err
				}
				out.Total = usageView(total)
				for _, row := range shares {
					out.Shares = append(out.Shares, api.UsageShare{Account: row.Account, Agent: row.Agent, Provider: row.Provider, Model: row.Model, Usage: usageView(row.Totals)})
				}
				return nil
			})
			reply(w, r, out, err)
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

func usageView(t accounts.Totals) api.Usage {
	return api.Usage{Runs: t.Runs, Pending: t.Pending, InputTokens: t.InputTokens, CachedInputTokens: t.CachedInputTokens,
		CacheWriteTokens: t.CacheWriteTokens, OutputTokens: t.OutputTokens, Missing: api.MissingUsage(t.Missing)}
}
