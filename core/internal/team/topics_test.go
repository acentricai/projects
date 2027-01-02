package team

import (
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

func TestTopics(t *testing.T) {
	f := newFamily(t)
	first, later := time.UnixMilli(1000).UTC(), time.UnixMilli(2000).UTC()
	add := func(who Subject, at time.Time) error {
		return f.write(t, func(tx *store.Tx) error { return f.s.AddTopic(tx, who, at) })
	}
	drop := func(who Subject) {
		t.Helper()
		check(t, f.write(t, func(tx *store.Tx) error { return f.s.DropTopic(tx, who) }))
	}
	// is returns the number of the latest change.
	is := func(want time.Time) (head int64) {
		t.Helper()
		check(t, f.db.Read(t.Context(), func(tx *store.Tx) error {
			m, err := FindMember(tx, f.member.Project, f.member.Member)
			if err != nil {
				return err
			}
			if !m.Topic.Equal(want) {
				t.Fatalf("topic since %v, want %v", m.Topic, want)
			}
			head, err = f.s.log.Head(tx)
			return err
		}))
		return head
	}
	none := is(time.Time{})
	drop(f.member)
	if is(time.Time{}) != none {
		t.Fatal("announced a change that is none")
	}
	check(t, add(f.member, first))
	added := is(first)
	if added == none {
		t.Fatal("open browsers do not hear of it")
	}
	check(t, add(f.member, later))
	if is(first) != added {
		t.Fatal("it has changed without a reason")
	}
	drop(f.member)
	if is(time.Time{}) == added {
		t.Fatal("open browsers do not hear of it")
	}
	check(t, add(f.member, later))
	is(later)

	archive := func(on bool) {
		t.Helper()
		check(t, f.write(t, func(tx *store.Tx) error { return f.s.SetArchived(tx, f.member.Agent, on) }))
	}
	archive(true)
	is(time.Time{})
	archived := f.member
	archived.Archived = true
	want(t, add(archived, later), problem.Conflict)
	archive(false)
	is(time.Time{})

	for _, who := range []Subject{f.manager, f.helper, f.person} {
		want(t, add(who, first), problem.Denied)
	}
	// A release without topics leaves the column empty.
	check(t, f.write(t, func(tx *store.Tx) error {
		if all, err := Undecided(tx); err != nil || len(all) != 0 {
			t.Error("undecided", all, err)
		}
		if _, err := tx.Exec(`UPDATE members SET topic_since=NULL WHERE id IN (?, ?)`, f.manager.Member, f.member.Member); err != nil {
			return err
		}
		all, err := Undecided(tx)
		if len(all) != 1 || all[0] != f.member {
			t.Error("undecided", all)
		}
		return err
	}))
	is(time.Time{})
	drop(f.member)
	check(t, f.db.Read(t.Context(), func(tx *store.Tx) error {
		all, err := Undecided(tx)
		if len(all) != 0 {
			t.Error("undecided", all)
		}
		return err
	}))
}
