package accounts

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
)

type limitProvider struct {
	*catalogProvider
	report provider.Limits
	err    error
	probes int
}

func (p *limitProvider) Limits(context.Context) (provider.Limits, error) {
	p.probes++
	return p.report, p.err
}

func limitService(t *testing.T) (*Service, id.Account, *limitProvider) {
	t.Helper()
	s, id, catalog := modelService(t)
	p := &limitProvider{catalogProvider: catalog, report: provider.Limits{AccountID: string(id), Provider: "test", CheckedAt: time.Now().UTC()}}
	s.providers["test"] = func(context.Context, provider.Profile) (provider.Provider, error) { return p, nil }
	return s, id, p
}

func TestLimitWindows(t *testing.T) {
	s, id, p := limitService(t)
	ctx := t.Context()
	now := p.report.CheckedAt
	p.report.Plan = "owner plan"
	p.report.OrdinaryUsageAllowed = new(false)
	p.report.Pools = []provider.LimitPool{
		{ID: "a", SpendControlReached: new(false), Credits: &provider.CreditBalance{HasCredits: true, Balance: "13.37"},
			IndividualLimit: &provider.SpendLimit{Limit: "unlimited", Used: "0.10", ResetsAt: now.Add(time.Hour)}},
		{ID: "b", SpendControlReached: new(true), ReachedType: "workspace_member_usage_limit_reached"},
		{ID: "c", SpendControlReached: new(true)},
	}
	p.report.Windows = []provider.LimitWindow{
		{ID: "shared", UsedPercent: 0},
		{ID: "main-pool", PoolID: "a", UsedPercent: 12.5, ModelPrefixes: []string{"mai", "main", "private"}},
		{ID: "weekly", PoolID: "b", UsedPercent: 100, ModelPrefixes: []string{"other"}, ResetsAt: now.Add(time.Hour)},
		{ID: "unknown-reset", PoolID: "b", UsedPercent: 100, ModelPrefixes: []string{"other"}},
		{ID: "elapsed", PoolID: "b", UsedPercent: 100, ModelPrefixes: []string{"other"}, ResetsAt: now},
	}
	owner, err := s.Limits(ctx, id)
	if err != nil || p.reads.Load() != 0 || owner.Plan != "owner plan" || len(owner.Pools) != 3 || len(owner.Windows) != 5 || owner.OrdinaryUsageAllowed == nil || *owner.OrdinaryUsageAllowed || owner.ExtraUsageEnabled != nil {
		t.Fatal("lost account controls", err)
	}
	if pool := owner.Pools[0]; pool.Credits.Balance != "13.37" || pool.IndividualLimit.Used != "0.10" || pool.IndividualLimit.RemainingPercent != nil || pool.IndividualLimit.ResetsAt != now.Add(time.Hour) {
		t.Fatal("incorrect spending evidence")
	}
	if *owner.Pools[0].SpendControlReached || !*owner.Pools[1].SpendControlReached || !*owner.Pools[2].SpendControlReached {
		t.Fatal("pool controls merged")
	}
	main, err := s.PreviewLimits(ctx, id, Grants{id: {"main": {}}}, "")
	if err != nil || len(main.Windows) != 2 || len(main.Pools) != 1 || main.Pools[0].ID != "a" || main.Windows[0].Models != nil || main.Windows[0].RemainingPercent != 100 || main.Windows[1].RemainingPercent != 87.5 || !slices.Equal(main.Windows[1].Models, []string{"main"}) {
		t.Fatal("wrong granted windows", err)
	}
	if main.Plan != "" || main.Pools[0].Credits != nil || main.Windows[1].ModelPrefixes != nil || main.ExtraUsageEnabled != nil {
		t.Fatal("preview retained unrelated data")
	}
	if limit := main.Pools[0].IndividualLimit; limit == nil || limit.ResetsAt != now.Add(time.Hour) {
		t.Fatal("missing spend reset time")
	}
	other, err := s.PreviewLimits(ctx, id, Grants{id: {"main": {}, "other": {}}}, "other")
	if err != nil || len(other.Windows) != 4 || len(other.Pools) != 1 || other.Pools[0].ReachedType == "" {
		t.Fatal("incorrect model view", err)
	}
	w := other.Windows
	if !w[1].Exhausted || w[1].ResetsAt != now.Add(time.Hour) || !w[2].Exhausted || !w[2].ResetsAt.IsZero() || w[2].NeedsRefresh || w[3].Exhausted || !w[3].NeedsRefresh {
		t.Fatal("merged or guessed reset")
	}
	p.report.Windows = p.report.Windows[2:]
	main, err = s.PreviewLimits(ctx, id, Grants{id: {"main": {}}}, "")
	if err != nil || main.Unavailable != "no_matching_windows" || main.Windows == nil || len(main.Windows) != 0 || p.probes != 4 {
		t.Fatal("stale or unrelated data")
	}
}

func TestLimitAdmission(t *testing.T) {
	s, id, p := limitService(t)
	ctx := t.Context()
	for _, g := range []Grants{nil, {"other": {"main": {}}}, {id: {"main": nil}}, {id: {"other": {}}}} {
		if _, err := s.PreviewLimits(ctx, id, g, "main"); !errors.Is(err, ErrDenied) {
			t.Fatal("accepted an ungranted model", err)
		}
	}
	if _, err := s.PreviewLimits(ctx, id, Grants{id: {"main": {DisabledReasoning: []provider.Reasoning{"invalid"}}}}, ""); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if p.reads.Load() != 0 || p.probes != 0 {
		t.Fatal("denial reached provider")
	}
	if _, err := s.PreviewLimits(ctx, id, Grants{id: {"stale": {}}}, ""); !errors.Is(err, provider.ErrModel) || p.probes != 0 {
		t.Fatal("unknown model reached limits probe", err)
	}
	p.report.Windows = []provider.LimitWindow{{ID: "private"}}
	p.err = provider.ErrLimitsUnavailable
	if report, err := s.Limits(ctx, id); !errors.Is(err, p.err) || len(report.Windows) > 0 {
		t.Fatal("partial results after failed read")
	}
	p.err = nil
	at := p.report.CheckedAt
	p.report.CheckedAt = time.Time{}
	if _, err := s.Limits(ctx, id); !errors.Is(err, provider.ErrProtocol) {
		t.Fatal("missing check time", err)
	}
	p.report.CheckedAt = at
	p.report.AccountID = "someone else"
	if report, err := s.Limits(ctx, id); !errors.Is(err, provider.ErrIsolation) || len(report.Windows) > 0 || p.closes.Load() != 1 {
		t.Fatal("profile mismatch did not discard provider")
	}
}

// A limit snapshot is not a refusal. Only the provider can refuse a turn,
// and even then the caller must decide whether to wait or repair.
func TestLimitRefusal(t *testing.T) {
	s, id, p := limitService(t)
	g := Grants{id: {"main": {}, "other": {}}}
	ctx := t.Context()
	p.report.Windows = []provider.LimitWindow{{ID: "full", UsedPercent: 100, ResetsAt: time.Now().Add(time.Hour)}}
	if _, err := s.Limits(ctx, id); err != nil {
		t.Fatal(err)
	}
	var calls int
	attempt := func(model string, result error) error {
		return s.WithSelection(ctx, owner, Choice{Account: id, Model: model}, g, func(context.Context, Sessions) error { calls++; return result })
	}
	for _, other := range []error{nil, provider.ErrSessionLost, context.Canceled, errors.New("usage limit exceeded")} {
		if err := attempt("main", other); err != other {
			t.Fatal("guessed a refusal", err)
		}
	}
	limit := &provider.LimitError{Kind: provider.RateLimit}
	err := attempt("main", errors.Join(limit, provider.ErrSessionLost))
	if !errors.Is(err, limit) || !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal("lost refusal or recovery requirement")
	}
	if err := attempt("other", nil); err != nil || calls != 6 || p.probes != 1 {
		t.Fatal("unrelated work interrupted or turn replayed")
	}
}
