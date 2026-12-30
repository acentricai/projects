package workflows

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func (d *desk) members() Members { return Members{Mail: d.Mail, Machines: d.machines} }

// as asks for the first agent of a member, for the Manager or for the owner.
func (d *desk) as(r team.Role) Who {
	return func(tx *store.Tx) (team.Subject, error) {
		if r == team.Human {
			return team.Resolve(tx, team.Owner(d.member.Project))
		}
		if r == team.Manager {
			return team.Primary(tx, d.member.Project, "")
		}
		return team.Find(tx, d.member.Agent)
	}
}

// facts counts what a creation leaves behind.
func (d *desk) facts() (out struct{ members, machines, receipts, messages int }) {
	d.t.Helper()
	check(d.t, d.DB.Read(d.t.Context(), func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT (SELECT count(*) FROM members), (SELECT count(*) FROM machines), (SELECT count(*) FROM receipts), (SELECT count(*) FROM messages)`).
			Scan(&out.members, &out.machines, &out.receipts, &out.messages)
	}))
	return out
}

func (d *desk) profile(m id.Member) (p team.Family, c accounts.Choice) {
	d.t.Helper()
	check(d.t, d.DB.Read(d.t.Context(), func(tx *store.Tx) (err error) {
		if p, err = team.FindMember(tx, d.member.Project, m); err == nil {
			c, _, _, err = team.Assignment(tx, p.Agent)
		}
		return err
	}))
	return p, c
}

// d2 stands for the second account of a desk that is not there yet.
const d2 id.Account = "second"

// hire adds a third subagent.
func (d *desk) hire() error {
	return d.write(func(tx *store.Tx) error {
		_, err := d.Team.CreateSubagent(tx, d.member, team.NewSubagent{Name: "c", Choice: accounts.Choice{Account: d.one, Model: "both"}})
		return err
	})
}

func (d *desk) grant(g accounts.Grants) error {
	return d.write(func(tx *store.Tx) error { return d.Team.SetGrants(tx, d.member.Project, g) })
}

func TestCreateMember(t *testing.T) {
	d := newDesk(t)
	s := d.members()
	n := NewMember{Name: "Review", Prefer: true, Message: "Look at it", Choice: accounts.Choice{Account: d.one, Model: "both"}}
	before := d.facts()
	first, err := s.Create(t.Context(), d.as(team.Manager), "once", n)
	check(t, err)
	p, choice := d.profile(first.Member)
	if p.Name != "Review" || p.Creator != team.Manager || choice.Reasoning != provider.ReasoningHigh {
		t.Fatal(p, choice)
	}
	st, err := d.machines.Status(t.Context(), first.Machine)
	if err != nil || st.Size != "small" || st.Project != first.Project {
		t.Fatal(st, err)
	}
	// It is not ready yet, and the message waits for it.
	check(t, d.DB.Read(t.Context(), func(tx *store.Tx) error {
		if ready, err := d.machines.Ready(tx, first.Machine); err != nil || ready {
			t.Error("ready", err)
		}
		list, _, err := messages.After(tx, first.Member, 0)
		if err != nil || len(list) != 0 {
			t.Error("the owner sees what the Manager wrote", list, err)
		}
		in, err := d.Loop.Inputs(tx, first.Agent, 0, 10)
		if err != nil || len(in) != 1 {
			t.Error("input", in, err)
		}
		return nil
	}))
	after := d.facts()
	if after.members != before.members+1 || after.machines != before.machines+1 || after.receipts != before.receipts+1 || after.messages != before.messages+1 {
		t.Fatal(before, after)
	}

	// The key finds the member again, whatever is allowed or named how by now.
	check(t, d.write(func(tx *store.Tx) error { return d.Team.Rename(tx, first.Member, "Other") }))
	check(t, d.grant(nil))
	again, err := s.Create(t.Context(), d.as(team.Manager), "once", n)
	if err != nil || again.Member != first.Member || again.Name != "Other" {
		t.Fatal(again, err)
	}
	other := n
	other.Size = "large"
	_, err = s.Create(t.Context(), d.as(team.Manager), "once", other)
	want(t, err, store.ErrConflict)
	if d.facts() != after {
		t.Fatal(d.facts())
	}
	// Not even a member that is gone frees the key.
	check(t, d.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM members WHERE id=?`, first.Member)
		return err
	}))
	_, err = s.Create(t.Context(), d.as(team.Manager), "once", n)
	want(t, err, problem.NotFound)
}

// The owner and the Manager can use the same key. An option of one member is not
// for the next one.
func TestCreateMemberSizes(t *testing.T) {
	d := newDesk(t)
	s := d.members()
	n := NewMember{Name: "a", Size: "xlarge", Choice: accounts.Choice{Account: d.one, Model: scripted.Model}}
	size := func(by team.Role, want string) id.Member {
		t.Helper()
		m, err := s.Create(t.Context(), d.as(by), "k", n)
		check(t, err)
		st, err := d.machines.Status(t.Context(), m.Machine)
		if p, _ := d.profile(m.Member); err != nil || st.Size != want || p.Creator != by {
			t.Fatal(st.Size, p.Creator, err)
		}
		return m.Member
	}
	a := size(team.Manager, "xlarge")
	n.Size = ""
	if size(team.Human, "small") == a {
		t.Fatal("the owner got the member of the Manager")
	}
}

// Whatever goes wrong, there is no member, Machine, message or used key.
func TestCreateMemberLeavesNothing(t *testing.T) {
	d := newDesk(t)
	s := d.members()
	good := NewMember{Name: "a", Message: "Go", Choice: accounts.Choice{Account: d.one, Model: "both"}}
	before := d.facts()
	for what, x := range map[string]struct {
		by   team.Role
		edit func(*NewMember)
		want error
	}{
		"a member asks":     {team.Member, func(*NewMember) {}, problem.Denied},
		"no name":           {team.Manager, func(n *NewMember) { n.Name = " " }, problem.Invalid},
		"long name":         {team.Manager, func(n *NewMember) { n.Name = strings.Repeat("x", 257) }, problem.Invalid},
		"no account":        {team.Manager, func(n *NewMember) { n.Choice.Account = "" }, problem.Denied},
		"no model":          {team.Manager, func(n *NewMember) { n.Choice.Model = "" }, problem.Invalid},
		"no grant":          {team.Manager, func(n *NewMember) { n.Choice.Model = "other" }, problem.Denied},
		"unknown size":      {team.Manager, func(n *NewMember) { n.Size = "bogus" }, problem.Invalid},
		"long message":      {team.Manager, func(n *NewMember) { n.Message = strings.Repeat("x", 2<<20+1) }, problem.TooLarge},
		"file is gone":      {team.Human, func(n *NewMember) { n.Uploads = []id.Attachment{"at-gone"} }, problem.Invalid},
		"file, no message":  {team.Human, func(n *NewMember) { n.Uploads, n.Message = []id.Attachment{"at-gone"}, "" }, problem.Invalid},
		"path, no message":  {team.Manager, func(n *NewMember) { n.Attach, n.Message = []string{"~/a"}, "" }, problem.Invalid},
		"path is invalid":   {team.Manager, func(n *NewMember) { n.Attach = []string{"~/a", "b"} }, messages.ErrCapture},
		"unknown reasoning": {team.Manager, func(n *NewMember) { n.Choice.Reasoning = "bogus" }, problem.Invalid},
	} {
		n := good
		x.edit(&n)
		if _, err := s.Create(t.Context(), d.as(x.by), "k", n); !errors.Is(err, x.want) {
			t.Errorf("%s: %v", what, err)
		}
		if d.facts() != before {
			t.Fatal(what, d.facts())
		}
	}
	check(t, d.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE machines SET state='provisioning'`)
		return err
	}))
	_, err := s.Create(t.Context(), d.as(team.Manager), "k", good)
	want(t, err, problem.Busy)
}

// The Manager passes on what it may delegate, and that counts when the member is
// saved. A repeated request asks for nothing.
func TestCreateMemberResources(t *testing.T) {
	d := newDesk(t)
	s := d.members()
	set := func(sql string, args ...any) {
		t.Helper()
		check(t, d.write(func(tx *store.Tx) error { _, err := tx.Exec(sql, args...); return err }))
	}
	granted := func() (out []string) {
		t.Helper()
		check(t, d.DB.Read(t.Context(), func(tx *store.Tx) (err error) {
			rows, err := tx.Query(`SELECT r.name||' '||m.name FROM resource_grants g JOIN resources r ON r.id=g.resource JOIN members m ON m.id=g.member ORDER BY 1`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var x string
				if err := rows.Scan(&x); err != nil {
					return err
				}
				out = append(out, x)
			}
			return rows.Err()
		}))
		return out
	}
	for name, delegate := range map[string]bool{"files": true, "mail": true, "bank": false} {
		set(`INSERT INTO resources(id,project,name,description,endpoint,bearer,tools,managed_by,delegate) VALUES(?,?,?,'','','','[]','human',?)`, "r-"+name, d.member.Project, name, delegate)
	}
	n := NewMember{Name: "New", Resources: []string{"mail", "files"}, Choice: accounts.Choice{Account: d.one, Model: "both"}}
	before := d.facts()
	for name, x := range map[string]error{"bank": problem.Denied, "gone": problem.NotFound, "files": problem.Invalid} {
		bad := n
		bad.Resources = []string{"files", name}
		_, err := s.Create(t.Context(), d.as(team.Manager), "k", bad)
		want(t, err, x)
	}
	d.old.check = func() error { set(`UPDATE resources SET delegate=0 WHERE name='files'`); return nil }
	_, err := s.Create(t.Context(), d.as(team.Manager), "k", n)
	want(t, err, problem.Denied)
	if d.facts() != before || granted() != nil {
		t.Fatal(d.facts(), granted())
	}

	d.old.check = func() error { return nil }
	set(`UPDATE resources SET delegate=1 WHERE name='files'`)
	first, err := s.Create(t.Context(), d.as(team.Manager), "k", n)
	check(t, err)
	if got := granted(); !slices.Equal(got, []string{"files New", "mail New"}) {
		t.Fatal(got)
	}
	set(`DELETE FROM resources WHERE name='files'`)
	again, err := s.Create(t.Context(), d.as(team.Manager), "k", n)
	if err != nil || again.Member != first.Member || len(granted()) != 1 {
		t.Fatal(again, err, granted())
	}
	n.Resources = []string{"files", "mail"}
	_, err = s.Create(t.Context(), d.as(team.Manager), "k", n)
	want(t, err, store.ErrConflict)
}

// The Manager sends files from its own Machine with the brief. They are read only
// once, and nothing stays of them without a member.
func TestCreateMemberAttach(t *testing.T) {
	d := newDesk(t)
	s := d.members()
	files := func() (n int) {
		t.Helper()
		check(t, d.DB.Read(t.Context(), func(tx *store.Tx) error {
			return tx.QueryRow(`SELECT count(*) FROM attachments`).Scan(&n)
		}))
		return n
	}
	n := NewMember{Name: "New", Message: "Read these", Attach: []string{"~/b", "/a"}, Choice: accounts.Choice{Account: d.one, Model: "both"}}
	before := d.facts()
	d.disk.read = func() { check(t, d.grant(accounts.Grants{d.two: {"both": {}}})) }
	_, err := s.Create(t.Context(), d.as(team.Manager), "k", n)
	want(t, err, problem.Denied)
	if d.facts() != before || files() != 0 {
		t.Fatal(d.facts(), files())
	}

	d.disk.read = nil
	check(t, d.grant(accounts.Grants{d.one: {"both": {}}}))
	first, err := s.Create(t.Context(), d.as(team.Manager), "k", n)
	check(t, err)
	reads := d.disk.reads
	again, err := s.Create(t.Context(), d.as(team.Manager), "k", n)
	if err != nil || again.Member != first.Member || d.disk.reads != reads {
		t.Fatal(again, err, d.disk.reads)
	}
	check(t, d.DB.Read(t.Context(), func(tx *store.Tx) error {
		list, err := messages.List(tx, first, messages.Filter{Limit: 10})
		if err == nil && (len(list) != 1 || len(list[0].Attachments) != 2 || list[0].Attachments[0].Name != "b" || list[0].Attachments[1].Name != "a") {
			t.Errorf("%+v", list)
		}
		return err
	}))
	n.Attach = []string{"/a", "~/b"}
	_, err = s.Create(t.Context(), d.as(team.Manager), "k", n)
	want(t, err, store.ErrConflict)
	if files() != 2 {
		t.Fatal(files())
	}
}

// A grant that is taken away while the provider checks the choice counts.
func TestCreateMemberRevokedMeanwhile(t *testing.T) {
	d := newDesk(t)
	s := d.members()
	before := d.facts()
	d.old.check = func() error { return d.grant(accounts.Grants{d.two: {"both": {}}}) }
	n := NewMember{Name: "a", Choice: accounts.Choice{Account: d.one, Model: "both"}}
	_, err := s.Create(t.Context(), d.as(team.Manager), "k", n)
	want(t, err, problem.Denied)
	if d.facts() != before {
		t.Fatal(d.facts())
	}
	n.Choice.Account = d.two
	_, err = s.Create(t.Context(), d.as(team.Manager), "k", n)
	check(t, err)
}

func TestUpdateMember(t *testing.T) {
	d := newDesk(t)
	s := d.members()
	level := func(r provider.Reasoning) func(accounts.Choice) accounts.Choice {
		return func(c accounts.Choice) accounts.Choice { c.Reasoning, c.Persistent = r, false; return c }
	}
	edit := func(target error, e Edit) accounts.Choice {
		t.Helper()
		_, c, err := s.Update(t.Context(), d.as(team.Member), e)
		want(t, err, target)
		if err != nil {
			return accounts.Choice{}
		}
		if _, saved := d.profile(d.member.Member); saved != c {
			t.Fatal("got", c, "but saved", saved)
		}
		return c
	}
	start := d.models()
	edit(problem.Invalid, Edit{Name: "Rejected", Account: d.two})
	edit(problem.Invalid, Edit{Account: d.two, Reasoning: level("low")})
	edit(problem.Denied, Edit{Name: "Rejected", Model: "other"})
	edit(problem.Invalid, Edit{Name: strings.Repeat("x", 257), Model: "both"})
	d.new.check = func() error { return errors.New("private text of the provider") }
	edit(problem.Unavailable, Edit{Name: "Rejected", Account: d.two, Model: "both"})
	d.new.check = func() error { return nil }
	if p, _ := d.profile(d.member.Member); p.Name != "Ada" || d.models() != start {
		t.Fatal("changed only a part", p, d.models())
	}
	if c := edit(nil, Edit{Reasoning: level("low")}); c.Reasoning != "low" || c.Model != scripted.Model {
		t.Fatal(c)
	}
	if c := edit(nil, Edit{Account: d.one, Model: scripted.Model}); c.Reasoning != "low" {
		t.Fatal("the same model lost its reasoning", c)
	}
	if c := edit(nil, Edit{Model: "old"}); c.Reasoning != "high" {
		t.Fatal("another model did not prefer high", c)
	}
	if c := edit(nil, Edit{Model: "both", Reasoning: level("low")}); c.Reasoning != "low" {
		t.Fatal(c)
	}
	if got := d.models(); got != "one both both old" {
		t.Fatal("the subagents changed with the model", got)
	}
	// Another account is for the family. What it cannot do becomes the member's choice.
	check(t, d.control(s.Pause, d.member.Agent))
	if c := edit(nil, Edit{Name: " After ", Account: d.two, Model: scripted.Model}); c.Account != d.two || c.Reasoning != "high" {
		t.Fatal(c)
	}
	if p, _ := d.profile(d.member.Member); p.Name != "After" || d.models() != "two scripted both scripted" {
		t.Fatal(p, d.models())
	}
	if got := d.states(d.member); got[0] != "paused" {
		t.Fatal("another account resumed it", got)
	}
}

// Another choice ends the limit of the old one, but only a message starts a turn.
func TestUpdateMemberAtLimit(t *testing.T) {
	d := newDesk(t)
	d.old.limit = &provider.LimitError{Kind: provider.UsageLimit, ResetsAt: time.Now().Add(time.Hour)}
	d.run()
	_, err := d.owner("a", nil)
	check(t, err)
	d.await(d.member, func(st loop.Status) bool { return st.Waiting == loop.Limit })
	for _, x := range []struct {
		edit Edit
		want loop.Reason
	}{{Edit{Name: "Other", Model: scripted.Model}, loop.Limit}, {Edit{Model: "both"}, loop.Ready}} {
		_, _, err := d.members().Update(t.Context(), d.as(team.Member), x.edit)
		check(t, err)
		d.await(d.member, func(st loop.Status) bool { return st.Waiting == x.want && st.Inputs == 1 })
	}
}

// An edit is meant for what was there when it began. If somebody changes the same
// thing while the provider is asked, nothing of the later one is saved.
func TestUpdateMemberMeanwhile(t *testing.T) {
	other := func(e Edit) func(*desk) error {
		return func(d *desk) error {
			if e.Account == d2 {
				e.Account = d.two
			}
			_, _, err := d.members().Update(d.t.Context(), d.as(team.Member), e)
			return err
		}
	}
	for what, x := range map[string]struct {
		slow   Edit
		first  func(*desk) error
		want   error
		name   string
		models string
	}{
		"name":              {Edit{Name: "Slow", Model: "both"}, other(Edit{Name: "First"}), team.ErrChanged, "First", "one scripted both old"},
		"model":             {Edit{Name: "Slow", Model: "both"}, other(Edit{Model: "old"}), team.ErrChanged, "Ada", "one old both old"},
		"account":           {Edit{Model: "both"}, other(Edit{Account: d2, Model: scripted.Model}), team.ErrChanged, "Ada", "two scripted both scripted"},
		"both accounts":     {Edit{Account: d2, Model: "both"}, other(Edit{Model: "old"}), team.ErrChanged, "Ada", "one old both old"},
		"grants":            {Edit{Model: "both"}, func(d *desk) error { return d.grant(accounts.Grants{d.one: {"both": {}}}) }, team.ErrChanged, "Ada", "one scripted both old"},
		"another subagent":  {Edit{Account: d2, Model: "both"}, (*desk).hire, team.ErrChanged, "Ada", "one scripted both both old"},
		"seen before":       {Edit{Revision: 1, Model: "both"}, other(Edit{Name: "First"}), team.ErrChanged, "First", "one scripted both old"},
		"something else":    {Edit{Model: "both"}, other(Edit{Name: "First"}), nil, "First", "one both both old"},
		"name, not a model": {Edit{Name: "Slow"}, nil, nil, "Slow", "one scripted both old"},
	} {
		t.Run(what, func(t *testing.T) {
			d := newDesk(t)
			if x.slow.Account == d2 {
				x.slow.Account = d.two
			}
			meanwhile := x.first
			ask := func() error {
				if first := meanwhile; first != nil {
					meanwhile = nil
					return first(d)
				}
				return nil
			}
			d.old.check, d.new.check = ask, ask
			_, _, err := d.members().Update(t.Context(), d.as(team.Member), x.slow)
			want(t, err, x.want)
			if p, _ := d.profile(d.member.Member); p.Name != x.name || d.models() != x.models {
				t.Fatal(p.Name, d.models())
			}
		})
	}
}

// Nobody knows yet how an uncertain turn ended, so the choice of its agent stays.
func TestUpdateMemberUncertain(t *testing.T) {
	d := newDesk(t)
	turn := func(a team.Subject, state string) {
		t.Helper()
		check(t, d.write(func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT OR REPLACE INTO turns(run,agent,session,provider,account,model,reasoning,persistent,state) VALUES(?,?,'s','scripted',?,'m','',0,?)`, "r-"+a.Agent, a.Agent, d.one, state)
			return err
		}))
	}
	edit := func(target error, e Edit) {
		t.Helper()
		_, _, err := d.members().Update(t.Context(), d.as(team.Member), e)
		want(t, err, target)
	}
	turn(d.member, "uncertain")
	before := d.models()
	edit(problem.Busy, Edit{Name: "Lost", Model: "old"})
	if p, _ := d.profile(d.member.Member); p.Name != "Ada" || d.models() != before {
		t.Fatal(p, d.models())
	}
	edit(nil, Edit{Name: "Fine"})
	turn(d.member, "active")
	turn(d.b, "uncertain")
	edit(nil, Edit{Model: "old"})
	edit(problem.Busy, Edit{Account: d.two, Model: "both"})
	if d.models() != "one old both old" {
		t.Fatal(d.models())
	}
	turn(d.b, "active")
	edit(nil, Edit{Account: d.two, Model: "both"})
}
