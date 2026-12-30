package workflows

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/problem"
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
			st, err := d.loop.Status(tx, []id.Agent{a.Agent})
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
	s := Members{Mail: d.Mail, Loop: d.loop}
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
	s := Members{Mail: d.Mail, Loop: d.loop}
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
