package workflows

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func (d *desk) delegate() Delegation {
	return Delegation{Members{Mail: d.Mail}, func(tx *store.Tx) (team.Subject, error) { return team.Find(tx, d.member.Agent) }}
}

func TestDelegationBriefAtomic(t *testing.T) {
	d := newDesk(t)
	del := d.delegate()
	before := d.models()
	for _, brief := range []string{" \t", "\x00", strings.Repeat("a", 2<<20+1)} {
		_, err := del.CreateChild(t.Context(), ChildOptions{Name: new("tester")}, brief)
		if err == nil || d.models() != before {
			t.Fatal("kept child without brief", err)
		}
	}
	brief := strings.Repeat("a", 2<<20)
	c, err := del.CreateChild(t.Context(), ChildOptions{Name: new("tester")}, brief)
	check(t, err)
	if c.Parent != d.member.Agent || c.Machine != d.member.Machine || c.Member != d.member.Member || c.Project != d.member.Project {
		t.Fatal(c)
	}
	check(t, d.DB.Read(t.Context(), func(tx *store.Tx) error {
		list, err := d.Loop.Inputs(tx, c.Agent, 0, 10)
		check(t, err)
		if len(list) != 1 || list[0].Text != brief || list[0].From != "parent" || list[0].Delivery != team.Direct {
			t.Fatal("wrong opening input")
		}
		return nil
	}))
	del.Resolve = func(tx *store.Tx) (team.Subject, error) { return c, nil }
	_, err = del.CreateChild(t.Context(), ChildOptions{}, "nested")
	want(t, err, problem.Denied)
}

func TestDelegationRevocation(t *testing.T) {
	for _, what := range []string{"grants", "caller", "parent choice"} {
		t.Run(what, func(t *testing.T) {
			d := newDesk(t)
			del := d.delegate()
			first := true
			d.old.check = func() error {
				if !first {
					return nil
				}
				first = false
				return d.write(func(tx *store.Tx) error {
					switch what {
					case "grants":
						return d.Team.SetGrants(tx, d.member.Project, accounts.Grants{})
					case "caller":
						return d.Team.SetArchived(tx, d.member.Agent, true)
					default:
						sel, _, err := team.Selections(tx, d.member.Member)
						if err != nil {
							return err
						}
						next := append([]team.Selection(nil), sel...)
						next[0].Choice.Model = "both"
						return d.Team.SetSelections(tx, d.member.Member, sel, next)
					}
				})
			}
			_, err := del.CreateChild(t.Context(), ChildOptions{Name: new("racer")}, "hello")
			if !errors.Is(err, team.ErrChanged) && !errors.Is(err, problem.Denied) {
				t.Fatal(err)
			}
			if strings.Count(d.models(), " ") != 3 {
				t.Fatal("saved stale delegation")
			}
		})
	}
}

func TestDelegatedDefaultsAndRename(t *testing.T) {
	d := newDesk(t)
	del := d.delegate()
	check(t, d.write(func(tx *store.Tx) error {
		sel, _, err := team.Selections(tx, d.member.Member)
		if err != nil {
			return err
		}
		next := append([]team.Selection(nil), sel...)
		next[0].Choice.Persistent = true
		return d.Team.SetSelections(tx, d.member.Member, sel, next)
	}))
	c, err := del.CreateChild(t.Context(), ChildOptions{Model: scripted.Model}, "analyze")
	check(t, err)
	verify := func(name, model, cwd string, persistent bool) {
		t.Helper()
		check(t, d.DB.Read(t.Context(), func(tx *store.Tx) error {
			now, err := team.Find(tx, c.Agent)
			check(t, err)
			current, _, _, err := team.Assignment(tx, c.Agent)
			check(t, err)
			if now.Name != name || now.Cwd != cwd || current.Model != model || current.Account != d.one || current.Persistent != persistent {
				t.Fatal(now, current)
			}
			return nil
		}))
	}
	verify("", scripted.Model, d.member.Cwd, true)
	check(t, d.write(func(tx *store.Tx) error { return d.Team.SetArchived(tx, d.a.Agent, true) }))
	opts := ChildOptions{Name: new("a"), Model: "both", Cwd: new("/missing")}
	_, err = del.UpdateChild(t.Context(), string(c.Agent), opts)
	want(t, err, problem.Conflict)
	verify("", scripted.Model, d.member.Cwd, true)
	opts.Name = new("inspector")
	_, err = del.UpdateChild(t.Context(), string(c.Agent), opts)
	check(t, err)
	verify("inspector", "both", "/missing", false)
	_, err = del.UpdateChild(t.Context(), "a", ChildOptions{Cwd: new("")})
	check(t, err)
}

func TestSubagentEditsDuringTurn(t *testing.T) {
	d := newDesk(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _ = d.Loop.Run(ctx, silent{}) }()
	t.Cleanup(func() { cancel(); d.Accounts.Close(); <-done })
	del := d.delegate()
	_, err := del.CreateChild(ctx, ChildOptions{Name: new("scout")}, "review")
	check(t, err)
	select {
	case turn := <-d.turns:
		defer turn.Finish("ok")
	case <-time.After(5 * time.Second):
		t.Fatal("no child turn")
	}
	_, err = del.UpdateChild(ctx, "scout", ChildOptions{Name: new("blocked"), Cwd: new("~/a"), Model: "both"})
	want(t, err, problem.Busy)
	got, err := del.UpdateChild(ctx, "scout", ChildOptions{Name: new("reporter"), Model: "both"})
	check(t, err)
	if got.Cwd != "" || got.Name != "reporter" {
		t.Fatal(got)
	}
}

// A name is not visible until the brief is durable. A competing create must
// not add its own brief to the winning child's inbox.
func TestSubagentNameRace(t *testing.T) {
	d := newDesk(t)
	del := d.delegate()
	at, release := faulttest.Block(t, "subagents/create/before-brief")
	opts := ChildOptions{Name: new("tester")}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	create := func(brief string) <-chan error {
		done := make(chan error, 1)
		go func() { _, err := del.CreateChild(ctx, opts, brief); done <- err }()
		return done
	}
	first := create("first")
	select {
	case <-at:
	case err := <-first:
		t.Fatal("did not reach opening input", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	check(t, d.DB.Read(ctx, func(tx *store.Tx) error {
		_, err := team.Child(tx, d.member, "tester")
		want(t, err, problem.NotFound)
		return nil
	}))
	second := create("second")
	release()
	check(t, <-first)
	want(t, <-second, problem.Conflict)
	check(t, d.DB.Read(ctx, func(tx *store.Tx) error {
		child, err := team.Child(tx, d.member, "tester")
		if err != nil {
			return err
		}
		in, err := d.Loop.Inputs(tx, child.Agent, 0, 10)
		if err != nil {
			return err
		}
		if len(in) != 1 || in[0].Text != "first" {
			t.Fatal("wrong opening input")
		}
		return nil
	}))
}

func TestUpdateSubagentUncertain(t *testing.T) {
	d := newDesk(t)
	del := d.delegate()
	check(t, d.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO turns(run,agent,session,provider,account,model,reasoning,persistent,state)
 VALUES(?,?,'s','scripted',?,'both','',0,'uncertain')`, "r-"+d.a.Agent, d.a.Agent, d.one)
		return err
	}))
	for _, opts := range []ChildOptions{
		{Name: new("renamed"), Model: "old"},
		{Name: new("renamed"), Reasoning: func(c accounts.Choice) accounts.Choice { c.Persistent = true; return c }},
	} {
		_, err := del.UpdateChild(t.Context(), string(d.a.Agent), opts)
		want(t, err, problem.Busy)
	}
	check(t, d.DB.Read(t.Context(), func(tx *store.Tx) error {
		a, err := team.Find(tx, d.a.Agent)
		if err != nil {
			return err
		}
		choice, _, _, err := team.Assignment(tx, a.Agent)
		if err != nil {
			return err
		}
		if a.Name != d.a.Name || choice != (accounts.Choice{Account: d.one, Model: "both"}) {
			t.Fatal("partial update", a.Name, choice)
		}
		return nil
	}))
	// The uncertainty belongs only to a, not the whole family.
	_, err := del.UpdateChild(t.Context(), string(d.b.Agent), ChildOptions{Model: "both"})
	check(t, err)
}
