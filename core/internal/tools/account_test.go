package tools

import (
	"context"
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/internal/link/protocol"
)

type accountProbe struct {
	provider.Provider
	profile provider.Profile
	during  func()
}

func (p *accountProbe) Models(ctx context.Context) (provider.Catalog, error) {
	p.during()
	return p.Provider.Models(ctx)
}

func (p *accountProbe) Limits(context.Context) (provider.Limits, error) {
	return provider.Limits{AccountID: p.profile.AccountID, Provider: "scripted", Plan: "private", CheckedAt: time.Now(), ZeroSpendCap: true,
		Pools: []provider.LimitPool{{ID: "second", IndividualLimit: &provider.SpendLimit{Unit: "private"}}},
		Windows: []provider.LimitWindow{
			{Kind: provider.LimitSession, Group: "Team", UsedPercent: 100, ResetsAt: time.Now().Add(-time.Hour)},
			{Kind: provider.LimitWeekly, PoolID: "second", ModelPrefixes: []string{"scr"}, UsedPercent: 25.5},
			{ID: "private", Label: "private", ModelPrefixes: []string{"other"}},
		}}, nil
}

func TestProjectCatalogControl(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	db := storetest.Open(t, events.Schema, accounts.Schema, team.Schema, loop.Schema)
	log := events.New()
	during := func() { t.Fatal("unexpected provider read") }
	var other id.Account
	ac := accounts.New(db, log, map[string]accounts.Factory{"scripted": func(ctx context.Context, profile provider.Profile) (provider.Provider, error) {
		p, err := scripted.New(nil).Open(ctx, profile)
		if profile.AccountID == string(other) {
			return p, err
		}
		return &accountProbe{p, profile, func() { during() }}, err
	}})
	defer ac.Close()
	engine, err := loop.New(ctx, db, log, ac)
	check(err)
	register := func(name string) id.Account {
		a, err := ac.Register(ctx, "scripted", name, storetest.Dir(t))
		check(err)
		return a.ID
	}
	first := register("First")
	other = register("Other")
	register("private")
	g := accounts.Grants{first: {scripted.Model: {DisabledReasoning: []provider.Reasoning{"high"}}}, other: {scripted.Model: {}}}
	create := func(name string) team.NewMember {
		return team.NewMember{Name: name, Machine: id.New[id.Machine](), Choice: accounts.Choice{Account: first, Model: scripted.Model}, Cwd: "~/repo"}
	}
	people := team.New(log)
	var manager, member, child team.Subject
	check(db.Write(ctx, func(tx *store.Tx) (err error) {
		manager, err = people.CreateProject(tx, team.NewProject{Name: "Project", Grants: g, Manager: create("")})
		if err != nil {
			return err
		}
		member, err = people.CreateMember(tx, manager, create("Bob"))
		if err != nil {
			return err
		}
		child, err = people.CreateSubagent(tx, member, team.NewSubagent{Name: "helper"})
		return err
	}))
	registry := New()
	check(registerAccounts(registry, db, ac, engine, func(tx *store.Tx, h id.Host, inv string) (team.Subject, error) {
		if h != "host" {
			return team.Subject{}, problem.Denied
		}
		return team.Resolve(tx, team.Agent(id.Agent(inv)))
	}))
	call := func(who team.Subject, ok bool, args ...string) []byte {
		t.Helper()
		out, err := registry.Execute(ctx, "host", protocol.Request{Args: args, Invocation: string(who.Agent)})
		check(err)
		if (out.ExitCode == 0) != ok || !ok && len(out.Stdout) > 0 {
			t.Fatal(args, "unexpected status", out.ExitCode, string(out.Stderr))
		}
		for _, hidden := range []string{"private", "email", "home", "plan", "workspace", "compaction", "spend", "credits", "speed"} {
			if strings.Contains(string(out.Stdout), hidden) {
				t.Fatal(args, "exposed", hidden)
			}
		}
		return out.Stdout
	}
	var list []projectAccount
	check(json.Unmarshal(call(manager, true, "account", "list"), &list))
	if len(list) != 2 || list[0].ID != first || list[1].ID != other {
		t.Fatal("wrong account list")
	}
	var current accountCurrent
	check(json.Unmarshal(call(member, true, "account", "current"), &current))
	if current.Account != first || current.Provider != "scripted" || current.ActiveChoice != nil {
		t.Fatal("wrong assignment")
	}
	call(member, false, "account", "list")
	call(member, false, "account", "models", string(other))
	call(member, false, "account", "limits", string(other))
	call(manager, false, "account", "limits", "--model", "other")
	for _, name := range []string{"current", "list", "models", "limits"} {
		call(child, false, "account", name)
		call(child, false, "help", "account", name)
	}
	if !strings.Contains(string(call(manager, true, "help", "account", "models")), "[ACCOUNT]") || strings.Contains(string(call(member, true, "help", "account", "models")), "[ACCOUNT]") {
		t.Fatal("role-specific help")
	}
	for _, args := range [][]string{{"list", "--models"}, {"current", "a"}, {"models", ""}, {"models", string(first), "b"}, {"models", "--model", "main"}, {"limits", "--model", ""}, {"limits", "--model", " "}, {"limits", "--all"}} {
		call(manager, false, append([]string{"account"}, args...)...)
	}
	during = func() {}
	var models []accountModel
	check(json.Unmarshal(call(member, true, "account", "models"), &models))
	if len(models) != 1 || models[0].Reasoning == nil || !slices.Equal(*models[0].Reasoning, []provider.Reasoning{"low"}) {
		t.Fatal("restricted reasoning")
	}
	call(member, true, "account", "models", string(first))
	check(json.Unmarshal(call(manager, true, "account", "models", string(other)), &models))
	if len(models) != 1 || models[0].DefaultReasoning != "high" {
		t.Fatal("wrong default")
	}
	var unsupported accountLimits
	check(json.Unmarshal(call(manager, true, "account", "limits", string(other)), &unsupported))
	if unsupported.Unavailable != provider.LimitsUnsupported || unsupported.Account != other || len(unsupported.Limits) != 0 {
		t.Fatal("wrong unsupported allowance")
	}
	var report accountLimits
	check(json.Unmarshal(call(member, true, "account", "limits", string(first), "--model", scripted.Model), &report))
	if report.Account != first || report.CheckedAt.IsZero() || len(report.Limits) != 2 ||
		report.Limits[0].Name != "Session · Team" || !report.Limits[0].NeedsRefresh || report.Limits[0].RemainingPercent != 0 ||
		report.Limits[1].Name != "Weekly · second" || report.Limits[1].RemainingPercent != 74.5 || !slices.Equal(report.Limits[1].Models, []string{scripted.Model}) {
		t.Fatal("wrong scoped limits")
	}
	// Revoke during a live probe, then archive during a second one. Neither
	// operation may return stale data even if the native request succeeded.
	during = func() {
		check(db.Write(ctx, func(tx *store.Tx) error {
			return people.SetGrants(tx, manager.Project, accounts.Grants{other: g[other]})
		}))
	}
	call(manager, false, "account", "models", string(first))
	check(db.Write(ctx, func(tx *store.Tx) error { return people.SetGrants(tx, manager.Project, g) }))
	during = func() {
		check(db.Write(ctx, func(tx *store.Tx) error { return people.SetArchived(tx, member.Agent, true) }))
	}
	call(member, false, "account", "limits")
	call(member, false, "account", "current")
	t.Run("current across switch", func(t *testing.T) {
		err := db.Read(ctx, func(tx *store.Tx) error {
			v, err := currentAccount(tx, accounts.Choice{Account: other, Model: "new", Persistent: true}, loop.Status{Run: "running", Choice: accounts.Choice{Account: first, Model: "old"}})
			if v.Account != other || v.Reasoning != "persistent" || v.ActiveChoice == nil || v.ActiveChoice.Account != first || v.ActiveChoice.Model != "old" {
				t.Fatal("missing active choice")
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestAccountModelView(t *testing.T) {
	models := accountModels([]accounts.Model{
		{ID: "unknown"},
		{ID: "none", Reasoning: []provider.Reasoning{}},
		{ID: "only", Reasoning: []provider.Reasoning{}, RequiresReasoning: true, Persistent: new(true)},
	})
	b, err := json.Marshal(models)
	if err != nil || !strings.Contains(string(b), `"reasoning":null`) || !strings.Contains(string(b), `"reasoning":[]`) ||
		models[2].Reasoning == nil || !slices.Equal(*models[2].Reasoning, []provider.Reasoning{"persistent"}) || models[2].DefaultReasoning != "persistent" {
		t.Fatal(string(b), err)
	}
}
