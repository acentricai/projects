package tools

import (
	"encoding/json/v2"
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func TestMemberUsage(t *testing.T) {
	o := newOffice(t)
	ctx := t.Context()
	name := o.add("Tester")
	var child team.Subject
	o.check(o.DB.Write(ctx, func(tx *store.Tx) error {
		primary, err := team.Primary(tx, o.manager.Project, id.Member(name))
		if err != nil {
			return err
		}
		child, err = o.Work.Team.CreateSubagent(tx, primary, team.NewSubagent{Name: "audit"})
		if err != nil {
			return err
		}
		turn := func(a team.Subject, u *provider.Usage) error {
			owner := accounts.Owner{Project: a.Project, Member: a.Member, Agent: a.Agent}
			op := accounts.Operation{Choice: accounts.Choice{Account: id.Account(o.account), Model: "test"}, Session: string(a.Agent), Run: id.New[id.Run]()}
			if err := accounts.BeginUsage(tx, owner, op); err != nil || u == nil {
				return err
			}
			return accounts.FinishUsage(tx, op, u)
		}
		if err := turn(primary, &provider.Usage{InputTokens: new(int64(10)), CachedInputTokens: new(int64(0)), CacheWriteTokens: new(int64(2))}); err != nil {
			return err
		}
		if err := turn(child, &provider.Usage{InputTokens: new(int64(6)), OutputTokens: new(int64(3))}); err != nil {
			return err
		}
		return turn(child, nil)
	}))
	o.call(o.control("archived", true, o.Work.Archive), nil, name)
	who := func(tx *store.Tx) (team.Subject, error) { return team.Find(tx, o.manager.Agent) }
	read := func(name string) memberUsage {
		t.Helper()
		report, err := o.usage(ctx, who, Call{Args: []string{name}})
		o.check(err)
		wire, err := jsonResult(report)
		o.check(err)
		var got memberUsage
		o.check(json.Unmarshal(wire.Stdout, &got))
		return got
	}
	got := read(name)
	total := got.Totals
	if total.Runs != 2 || total.Pending != 1 || *total.InputTokens != 16 || *total.CachedInputTokens != 0 || *total.CacheWriteTokens != 2 || *total.OutputTokens != 3 ||
		total.Missing.Input != 0 || total.Missing.Cached != 1 || total.Missing.Writes != 1 || total.Missing.Output != 1 || len(got.Breakdown) != 2 {
		t.Fatal("wrong member totals")
	}
	for _, row := range got.Breakdown {
		if string(row.Account) != o.account || row.Model != "test" || row.Provider != "scripted" || row.Runs != 1 {
			t.Fatal("wrong attribution")
		}
		if row.Agent == child.Agent {
			if row.CacheWriteTokens != nil || row.Missing.Writes != 1 || row.Pending != 1 {
				t.Fatal("wrong subagent usage")
			}
		} else if row.Agent != o.agent(name) || *row.CacheWriteTokens != 2 || row.Missing.Writes != 0 || row.Pending != 0 {
			t.Fatal("wrong primary usage")
		}
	}
	if self := read(string(o.manager.Member)); self.Totals.Runs != 0 || self.Breakdown == nil || len(self.Breakdown) != 0 {
		t.Fatal("wrong empty Manager report")
	}
	other := o.project("Other")
	o.call(o.usage, problem.NotFound, string(other.Member))
	o.call(o.usage, errUsage, name, "extra")
	refused := func(*store.Tx) (team.Subject, error) { return team.Subject{}, errManager }
	if _, err := o.usage(ctx, refused, Call{Args: []string{name}}); !errors.Is(err, errManager) {
		t.Fatal("failed to recheck the caller")
	}
}
