package workflows

import (
	"errors"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/automations"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/resources"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func (d *desk) control(do func(*store.Tx, team.Subject) error, a id.Agent) error {
	return d.write(func(tx *store.Tx) error {
		who, err := team.Find(tx, a)
		if err != nil {
			return err
		}
		return do(tx, who)
	})
}

func (d *desk) states(agents ...team.Subject) (out []loop.Activity) {
	d.t.Helper()
	check(d.t, d.DB.Read(d.t.Context(), func(tx *store.Tx) error {
		for _, a := range agents {
			st, err := d.Loop.Status(tx, []id.Agent{a.Agent})
			if err != nil {
				return err
			}
			out = append(out, st[a.Agent].Activity)
		}
		return nil
	}))
	return out
}

// A member rests with everything that belongs to it, and gets back what it had. A
// subagent that was archived or paused by itself stays so.
func TestArchive(t *testing.T) {
	d := newDesk(t)
	s := Members{Mail: d.Mail}
	all := []team.Subject{d.member, d.a, d.b}
	expect := func(want ...loop.Activity) {
		t.Helper()
		if got := d.states(all...); !slices.Equal(got, want) {
			t.Fatal(got, want)
		}
	}
	check(t, d.control(s.Archive, d.a.Agent))
	check(t, d.control(s.Pause, d.b.Agent))
	expect(loop.Idle, loop.Archived, loop.Paused)
	want(t, d.control(s.Pause, d.a.Agent), problem.Conflict)
	want(t, d.control(s.Resume, d.a.Agent), problem.Conflict)
	for range 2 {
		check(t, d.control(s.Archive, d.member.Agent))
		expect(loop.Archived, loop.Archived, loop.Archived)
	}
	want(t, d.control(s.Resume, d.member.Agent), problem.Conflict)
	for range 2 {
		check(t, d.control(s.Reopen, d.member.Agent))
		expect(loop.Idle, loop.Archived, loop.Paused)
	}
	check(t, d.control(s.Reopen, d.a.Agent))
	check(t, d.control(s.Resume, d.b.Agent))
	expect(loop.Idle, loop.Idle, loop.Idle)
	var got []events.Type
	check(t, d.DB.Read(t.Context(), func(tx *store.Tx) error {
		list, err := d.Log.Journal(tx, d.member.Project, 0, 100)
		for _, e := range list {
			if e.Member == d.member.Member {
				got = append(got, e.Type)
			}
		}
		manager, e := team.Primary(tx, d.member.Project, "")
		if refused := s.Archive(tx, manager); !errors.Is(refused, problem.Denied) {
			t.Error("archived the Manager", refused)
		}
		return errors.Join(err, e)
	}))
	if want := []events.Type{events.MemberCreated, events.MemberArchived, events.MemberUnarchived}; !slices.Equal(got, want) {
		t.Fatal(got)
	}
}

// Archiving ends the turns of a member and of its subagents, but nothing is lost.
func TestArchiveEndsTurns(t *testing.T) {
	d := newDesk(t)
	s := Members{Mail: d.Mail}
	d.run()
	_, err := d.owner("a", nil)
	check(t, err)
	turn := d.turn()
	check(t, d.control(s.Archive, d.member.Agent))
	select {
	case <-turn.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the turn goes on")
	}
	check(t, d.control(s.Reopen, d.member.Agent))
	d.turn().Finish("done")
}

// Deleting takes everything of a member and nothing else. Until its turns have
// ended, it is refused.
func TestDeleteMember(t *testing.T) {
	d := newDesk(t)
	s := d.members()
	d.run()
	manager := d.manager(t)
	other, err := s.Create(t.Context(), d.as(team.Manager), "other", NewMember{Name: "Other", Choice: accounts.Choice{Account: d.one, Model: scripted.Model}})
	check(t, err)
	n := NewMember{Name: "Gone", Message: "Go", Choice: accounts.Choice{Account: d.one, Model: scripted.Model}}
	m, err := s.Create(t.Context(), d.as(team.Manager), "k", n)
	check(t, err)
	check(t, d.write(func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO exposures(machine,port,ensure) VALUES(?,80,'')`, m.Machine); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO resources(id,project,name,description,endpoint,bearer,tools,managed_by,delegate) VALUES('rs-1',?,'files','','','','[]','human',1)`, m.Project); err != nil {
			return err
		}
		if err := resources.InitialGrants(tx, manager, m.Member, []id.Resource{"rs-1"}); err != nil {
			return err
		}
		if _, err := d.Team.CreateSubagent(tx, m, team.NewSubagent{Name: "sub"}); err != nil {
			return err
		}
		a, err := d.Automations.Access(tx, team.Agent(manager.Agent))
		if err != nil {
			return err
		}
		_, err = a.Create(automations.Create{Name: "rule", MemberID: m.Member, Action: automations.Action{Wake: "x"}})
		return err
	}))
	turn := d.turn()
	want(t, d.control(s.Delete, m.Agent), problem.Busy)
	check(t, d.control(s.Archive, m.Agent))
	select {
	case <-turn.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the turn goes on")
	}
	// The Machine is being prepared, which cannot be stopped half way.
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if err = d.control(s.Delete, m.Agent); !errors.Is(err, problem.Busy) || time.Now().After(end) {
			break
		}
	}
	want(t, err, problem.Conflict)
	check(t, d.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE machines SET problem='allocation' WHERE id=?`, m.Machine)
		return err
	}))
	check(t, d.control(s.Delete, m.Agent))

	check(t, d.DB.Read(t.Context(), func(tx *store.Tx) error {
		for _, q := range []string{
			`SELECT count(*) FROM members WHERE id=?1`, `SELECT count(*) FROM agents WHERE member=?1`, `SELECT count(*) FROM messages WHERE member=?1`,
			`SELECT count(*) FROM automations WHERE member=?1`, `SELECT count(*) FROM inputs WHERE agent=?2`, `SELECT count(*) FROM transcript WHERE agent=?2`,
			`SELECT count(*) FROM exposures WHERE machine=?3`, `SELECT count(*) FROM resource_grants WHERE member=?1`, `SELECT count(*) FROM machines WHERE id=?3 AND state<>'removing'`,
		} {
			var left int
			if err := tx.QueryRow(q, m.Member, m.Agent, m.Machine).Scan(&left); err != nil || left != 0 {
				t.Error(q, left, err)
			}
		}
		list, err := d.Log.Journal(tx, m.Project, 0, 100)
		if last := list[len(list)-1]; last.Type != events.MemberDeleted || last.Member != m.Member || string(last.Data) != `{"name":"Gone"}` {
			t.Error("no event", last)
		}
		return err
	}))
	d.profile(other.Member)
	d.profile(d.member.Member)
	before := d.facts()
	_, err = s.Create(t.Context(), d.as(team.Manager), "k", n)
	want(t, err, problem.NotFound)
	if d.facts() != before {
		t.Fatal("a late retry has an effect")
	}
	want(t, d.control(s.Delete, manager.Agent), problem.Denied)
	want(t, d.control(s.Delete, d.a.Agent), problem.Denied)
}

func (d *desk) manager(t *testing.T) (m team.Subject) {
	t.Helper()
	check(t, d.DB.Read(t.Context(), func(tx *store.Tx) (err error) { m, err = d.as(team.Manager)(tx); return err }))
	return m
}

// A message of the owner reopens an archived member while its automation fires, and
// somebody may archive it again. Whoever comes first, a firing has either woken the
// member once or was refused, and in the end all belongs together.
func TestReopenWhileFiring(t *testing.T) {
	d := newDesk(t)
	s := d.members()
	manager := d.manager(t)
	var rule automations.Definition
	access := func(tx *store.Tx) automations.Access {
		a, err := d.Automations.Access(tx, team.Agent(manager.Agent))
		check(t, err)
		return a
	}
	fire := func(key string) error {
		return d.write(func(tx *store.Tx) error {
			_, err := access(tx).Fire(rule.ID, automations.Manual{IdempotencyKey: key})
			return err
		})
	}
	check(t, d.write(func(tx *store.Tx) (err error) {
		rule, err = access(tx).Create(automations.Create{Name: "rule", MemberID: d.member.Member, Action: automations.Action{Wake: "wake"}})
		return err
	}))
	const rounds = 40
	fired := 0
	for i := range rounds {
		key := strconv.Itoa(i)
		check(t, d.control(s.Archive, d.member.Agent))
		var all sync.WaitGroup
		var sent, firing, archived error
		all.Go(func() { _, sent = d.owner(key, nil) })
		all.Go(func() { firing = fire(key) })
		if i%2 == 0 {
			all.Go(func() { archived = d.control(s.Archive, d.member.Agent) })
		}
		all.Wait()
		check(t, errors.Join(sent, archived))
		if firing == nil {
			fired++
		} else {
			want(t, firing, automations.ErrSuspended)
		}
	}
	check(t, d.control(s.Archive, d.member.Agent))
	want(t, fire("archived"), automations.ErrSuspended)
	_, err := d.owner("last", nil)
	check(t, err)
	check(t, fire("last"))

	check(t, d.DB.Read(t.Context(), func(tx *store.Tx) error {
		list, err := d.Loop.Inputs(tx, d.member.Agent, 0, 1000)
		wakes := 0
		for _, in := range list {
			if in.Trigger != nil {
				wakes++
			}
		}
		if wakes != fired+1 || len(list)-wakes != rounds+1 {
			t.Error(wakes, "wakes of", fired+1, "firings, and", len(list), "inputs")
		}
		now, e := access(tx).Get(rule.ID)
		if now.Archived || !now.Enabled {
			t.Error("the automation still rests", now)
		}
		return errors.Join(err, e)
	}))
	if got := d.states(d.member); got[0] == loop.Archived {
		t.Fatal(got)
	}
}
