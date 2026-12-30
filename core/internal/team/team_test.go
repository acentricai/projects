package team

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func want(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("got %v, want %v", err, target)
	}
}

// two projects with a Manager and a member each. The first member has a subagent.
type family struct {
	choice                            accounts.Choice
	db                                *store.DB
	s                                 *Service
	manager, member, second, helper   Subject
	otherManager, otherMember, person Subject
}

func (f *family) write(t *testing.T, fn func(*store.Tx) error) error {
	t.Helper()
	return f.db.Write(t.Context(), fn)
}

func newFamily(t *testing.T) *family {
	t.Helper()
	f := &family{db: storetest.Open(t, events.Schema, accounts.Schema, Schema), s: New(events.New())}
	ac := accounts.New(f.db, events.New(), map[string]accounts.Factory{"scripted": scripted.New(nil).Open})
	t.Cleanup(ac.Close)
	a, err := ac.Register(t.Context(), "scripted", "Test", storetest.Dir(t))
	check(t, err)
	f.choice = accounts.Choice{Account: a.ID, Model: "m"}
	member := func(name string) NewMember {
		return NewMember{Name: name, Machine: id.New[id.Machine](), Choice: f.choice, Cwd: "~/repo"}
	}
	check(t, f.write(t, func(tx *store.Tx) (err error) {
		grants := accounts.Grants{f.choice.Account: {"m": {}}}
		if f.manager, err = f.s.CreateProject(tx, NewProject{Name: "One", Grants: grants, Manager: member("")}); err != nil {
			return err
		}
		if f.otherManager, err = f.s.CreateProject(tx, NewProject{Name: "Two", Manager: member("")}); err != nil {
			return err
		}
		if f.member, err = f.s.CreateMember(tx, f.manager, member("Ada")); err != nil {
			return err
		}
		if f.person, err = Resolve(tx, Owner(f.manager.Project)); err != nil {
			return err
		}
		if f.second, err = f.s.CreateMember(tx, f.person, member("Bob")); err != nil {
			return err
		}
		if f.otherMember, err = f.s.CreateMember(tx, f.otherManager, member("Eve")); err != nil {
			return err
		}
		f.helper, err = f.s.CreateSubagent(tx, f.member, NewSubagent{Name: "helper"})
		return err
	}))
	return f
}

func TestRoute(t *testing.T) {
	f := newFamily(t)
	member, second, stranger := string(f.member.Member), string(f.second.Member), string(f.otherMember.Member)
	for _, tc := range []struct {
		what string
		from Subject
		to   string
		want id.Agent // Empty if there is no such recipient.
		how  Delivery
	}{
		{"owner to Manager", f.person, "manager", f.manager.Agent, Direct},
		{"owner to member", f.person, member, f.member.Agent, Direct},
		{"owner to stranger", f.person, stranger, "", ""},
		{"owner to self", f.person, "self", "", ""},
		{"owner to owner", f.person, "human", "", ""},
		{"owner to subagent", f.person, string(f.helper.Agent), "", ""},
		{"Manager to member", f.manager, member, f.member.Agent, Direct},
		{"Manager to self", f.manager, "self", f.manager.Agent, Notice},
		{"Manager by role", f.manager, "manager", "", ""},
		{"Manager by ID", f.manager, string(f.manager.Member), "", ""},
		{"Manager to stranger", f.manager, stranger, "", ""},
		{"Manager to subagent", f.manager, "helper", "", ""},
		{"member to Manager", f.member, "manager", f.manager.Agent, Notice},
		{"member to self", f.member, "self", f.member.Agent, Notice},
		{"member to member", f.member, second, "", ""},
		{"member to subagent by name", f.member, "helper", f.helper.Agent, Direct},
		{"member to subagent by ID", f.member, string(f.helper.Agent), f.helper.Agent, Direct},
		{"member to the subagent of another", f.second, "helper", "", ""},
		{"subagent to parent", f.helper, "parent", f.member.Agent, Notice},
		{"subagent to Manager", f.helper, "manager", "", ""},
		{"subagent to owner", f.helper, "human", "", ""},
		{"subagent to self", f.helper, "self", "", ""},
		{"to nobody", f.member, "", "", ""},
	} {
		check(t, f.db.Read(t.Context(), func(tx *store.Tx) error {
			r, err := Route(tx, tc.from, tc.to)
			if tc.want == "" {
				if !errors.Is(err, problem.NotFound) {
					t.Errorf("%s: %+v %v", tc.what, r, err)
				}
			} else if err != nil || r.Agent != tc.want || r.Delivery != tc.how {
				t.Errorf("%s: %+v %v", tc.what, r, err)
			}
			return nil
		}))
	}
	check(t, f.db.Read(t.Context(), func(tx *store.Tx) error {
		r, err := Route(tx, f.member, "human")
		if r.Role != Human || r.Project != f.member.Project || r.Delivery != ToHuman {
			t.Error(r)
		}
		_, nobody := Route(tx, Subject{}, "manager")
		want(t, nobody, problem.Denied)
		return err
	}))
}

func TestResolve(t *testing.T) {
	f := newFamily(t)
	check(t, f.db.Read(t.Context(), func(tx *store.Tx) error {
		_, err := Resolve(tx, Caller{})
		want(t, err, problem.Denied)
		_, err = Resolve(tx, Owner("pr-missing"))
		want(t, err, problem.NotFound)
		_, err = Resolve(tx, Agent("ag-missing"))
		want(t, err, problem.NotFound)
		who, err := Resolve(tx, Agent(f.helper.Agent))
		if who.Role != Subagent || who.Parent != f.member.Agent || who.Machine != f.member.Machine || who.Name != "helper" || who.Cwd != "~/repo" || who.Address() != string(f.helper.Agent) {
			t.Error(who)
		}
		if f.member.AddressFor(f.helper) != "parent" || f.member.AddressFor(f.manager) != string(f.member.Member) || f.manager.AddressFor(f.manager) != "self" {
			t.Error("wrong address")
		}
		return err
	}))
}

func TestAssignment(t *testing.T) {
	f := newFamily(t)
	read := func(a id.Agent) (c accounts.Choice, g accounts.Grants, revision int64) {
		t.Helper()
		check(t, f.db.Read(t.Context(), func(tx *store.Tx) (err error) { c, g, revision, err = Assignment(tx, a); return err }))
		return c, g, revision
	}
	c, g, before := read(f.helper.Agent)
	if c != f.choice || !reflect.DeepEqual(g, accounts.Grants{f.choice.Account: {"m": {}}}) {
		t.Fatal("a subagent has the choice of its parent and the grants of the project", c, g)
	}
	next := accounts.Grants{f.choice.Account: {"m": {DisablePersistent: true}, "gone": nil}}
	check(t, f.write(t, func(tx *store.Tx) error { return f.s.SetGrants(tx, f.member.Project, next) }))
	if _, g, after := read(f.helper.Agent); after <= before || len(g[f.choice.Account]) != 1 || !g[f.choice.Account]["m"].DisablePersistent {
		t.Fatal(g, before, after)
	}
	if _, g, _ := read(f.otherMember.Agent); len(g) != 0 {
		t.Fatal("grants reached another project", g)
	}
	want(t, f.write(t, func(tx *store.Tx) error { return f.s.SetGrants(tx, "pr-missing", next) }), problem.NotFound)
	want(t, f.write(t, func(tx *store.Tx) error {
		return f.s.SetGrants(tx, f.member.Project, accounts.Grants{"": {"m": {}}})
	}), problem.Invalid)
	if _, g, _ := read(f.member.Agent); len(g[f.choice.Account]) != 1 {
		t.Fatal("a refused change left something behind", g)
	}
}

func TestArchive(t *testing.T) {
	f := newFamily(t)
	all := []id.Agent{f.helper.Agent, f.member.Agent, f.second.Agent}
	active := func(n int) {
		t.Helper()
		check(t, f.db.Read(t.Context(), func(tx *store.Tx) error {
			on, err := Active(tx, all)
			if len(on) != n {
				t.Fatal(on)
			}
			return err
		}))
	}
	archive := func(a Subject, on bool) {
		t.Helper()
		check(t, f.write(t, func(tx *store.Tx) error { return f.s.SetArchived(tx, a.Agent, on) }))
	}
	active(3)
	archive(f.helper, true)
	active(2)
	archive(f.member, true)
	active(1)
	archive(f.member, false)
	active(2) // The helper was archived on its own.
	archive(f.helper, false)
	active(3)
}

func TestCreateRefusals(t *testing.T) {
	f := newFamily(t)
	member := NewMember{Name: "X", Machine: "m-x", Choice: f.choice}
	subagent := func(from Subject, n NewSubagent) func(*store.Tx) error {
		return func(tx *store.Tx) error { _, err := f.s.CreateSubagent(tx, from, n); return err }
	}
	create := func(by Subject, change func(*NewMember)) func(*store.Tx) error {
		return func(tx *store.Tx) error {
			n := member
			change(&n)
			_, err := f.s.CreateMember(tx, by, n)
			return err
		}
	}
	for what, tc := range map[string]struct {
		do   func(*store.Tx) error
		want problem.Kind
	}{
		"a member adds a member":        {create(f.member, func(*NewMember) {}), problem.Denied},
		"nobody adds a member":          {create(Subject{}, func(*NewMember) {}), problem.Denied},
		"no name":                       {create(f.manager, func(n *NewMember) { n.Name = " " }), problem.Invalid},
		"no Machine":                    {create(f.manager, func(n *NewMember) { n.Machine = "" }), problem.Invalid},
		"no model":                      {create(f.manager, func(n *NewMember) { n.Choice.Model = "" }), problem.Invalid},
		"a relative directory":          {create(f.manager, func(n *NewMember) { n.Cwd = "repo" }), problem.Invalid},
		"a subagent of the Manager":     {subagent(f.manager, NewSubagent{Name: "x"}), problem.Denied},
		"a subagent of a subagent":      {subagent(f.helper, NewSubagent{Name: "x"}), problem.Denied},
		"a subagent called human":       {subagent(f.member, NewSubagent{Name: "Human"}), problem.Invalid},
		"a subagent called like an ID":  {subagent(f.member, NewSubagent{Name: "ag-x"}), problem.Invalid},
		"a second subagent of the name": {subagent(f.member, NewSubagent{Name: "helper"}), problem.Conflict},
		"an unknown timezone": {func(tx *store.Tx) error {
			_, err := f.s.CreateProject(tx, NewProject{Name: "X", Timezone: "Mars/Base", Manager: member})
			return err
		}, problem.Invalid},
	} {
		if err := f.write(t, tc.do); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", what, err)
		}
	}
	check(t, f.write(t, subagent(f.second, NewSubagent{Name: "helper"}))) // Only unique for the member.
}

// The prompt must stay the same for a day, because providers cache it.
func TestInstructions(t *testing.T) {
	f := newFamily(t)
	check(t, f.db.Read(t.Context(), func(tx *store.Tx) error {
		morning := time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)
		a, err := Instructions(tx, f.member, morning, false)
		b, e := Instructions(tx, f.member, morning.Add(20*time.Hour), false)
		if a != b || !strings.Contains(a, `"current_date": "2026-12-30"`) || !strings.Contains(a, `"member_name": "Ada"`) {
			t.Error(a, b)
		}
		return errors.Join(err, e)
	}))
}

func TestProjects(t *testing.T) {
	f := newFamily(t)
	check(t, f.write(t, func(tx *store.Tx) error { return f.s.SetArchived(tx, f.member.Agent, true) }))
	check(t, f.db.Read(t.Context(), func(tx *store.Tx) error {
		all, err := Projects(tx)
		want := []Project{
			{ID: f.manager.Project, Name: "One", Timezone: "UTC", Manager: f.manager.Member, MemberCount: 2, Agent: f.manager.Agent, Machine: f.manager.Machine, Revision: 1},
			{ID: f.otherManager.Project, Name: "Two", Timezone: "UTC", Manager: f.otherManager.Member, MemberCount: 1, Agent: f.otherManager.Agent, Machine: f.otherManager.Machine, Revision: 1},
		}
		if !reflect.DeepEqual(all, want) {
			t.Error(all)
		}
		return err
	}))
}

func TestAccountRemovalGuard(t *testing.T) {
	f := newFamily(t)
	ac := accounts.New(f.db, events.New(), map[string]accounts.Factory{"scripted": scripted.New(nil).Open})
	defer ac.Close()
	extra, err := ac.Register(t.Context(), "scripted", "Second", storetest.Dir(t))
	check(t, err)
	p := f.manager.Project
	check(t, f.write(t, func(tx *store.Tx) error {
		if err := f.s.SetGrants(tx, p, accounts.Grants{extra.ID: {"other": {}}}); err != nil {
			return err
		}
		for _, k := range []id.Account{extra.ID, f.choice.Account} {
			if used, err := AccountInUse(tx, k); err != nil || !used {
				t.Errorf("missed grant or assignment: %s %v", k, err)
			}
		}
		return nil
	}))
	want(t, f.write(t, func(tx *store.Tx) error { return f.s.SetGrants(tx, p, accounts.Grants{"missing": {"other": {}}}) }), accounts.ErrMissing)
	want(t, f.write(t, func(tx *store.Tx) error {
		_, err := f.s.CreateMember(tx, f.manager, NewMember{Name: "New", Machine: "m-new", Choice: accounts.Choice{Account: "missing", Model: "other"}})
		return err
	}), accounts.ErrMissing)
}

func TestAgentChoiceMatchesAssignment(t *testing.T) {
	f := newFamily(t)
	check(t, f.db.Read(t.Context(), func(tx *store.Tx) error {
		wantChoice, _, wantRev, err := Assignment(tx, f.manager.Agent)
		if err != nil {
			return err
		}
		gotChoice, gotRev, err := AgentChoice(tx, f.manager.Agent)
		if err != nil {
			return err
		}
		if gotChoice != wantChoice || gotRev != wantRev {
			t.Fatalf("AgentChoice=(%v,%d), want (%v,%d)", gotChoice, gotRev, wantChoice, wantRev)
		}
		_, _, err = AgentChoice(tx, "ag-missing")
		want(t, err, problem.NotFound)
		return nil
	}))
}
