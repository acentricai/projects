package events

import (
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T) (*store.DB, *Log) {
	t.Helper()
	return storetest.Open(t, Schema), New()
}

func TestJournal(t *testing.T) {
	db, log := open(t)
	next, changes := log.NextJournal(), log.Next()
	check(t, db.Write(t.Context(), func(tx *store.Tx) error {
		return errors.Join(
			log.Record(tx, Event{Project: "pr-1", Member: "mb-1", Type: MemberCreated, Data: []byte(`{"name":"A"}`)}),
			log.Record(tx, Event{Project: "pr-2", Member: "mb-2", Type: MemberCreated}),
			log.Record(tx, Event{Project: "pr-1", Member: "mb-1", Type: MemberArchived}),
		)
	}))
	<-next
	select {
	case <-changes:
		t.Fatal("journal write woke change waiters")
	default:
	}
	var got []Event
	read := func(after int64) {
		check(t, db.Read(t.Context(), func(tx *store.Tx) (err error) { got, err = log.Journal(tx, "pr-1", after, 10); return err }))
	}
	read(0)
	if len(got) != 2 || got[0].Type != MemberCreated || string(got[0].Data) != `{"name":"A"}` || got[1].Type != MemberArchived || string(got[1].Data) != "{}" || got[0].At.IsZero() {
		t.Fatal(got)
	}
	read(got[0].Number)
	if len(got) != 1 || got[0].Type != MemberArchived {
		t.Fatal(got)
	}
	for _, bad := range []Event{{Member: "mb-1", Type: MemberIdle}, {Project: "pr-1", Type: MemberIdle}, {Project: "pr-1", Member: "mb-1", Type: "member.edited"}, {Project: "pr-1", Member: "mb-1", Type: MemberIdle, Data: []byte("{")}} {
		if err := db.Write(t.Context(), func(tx *store.Tx) error { return log.Record(tx, bad) }); err == nil {
			t.Error("recorded", bad)
		}
	}
}

func TestChanges(t *testing.T) {
	db, log := open(t)
	touch := func(ids ...string) error {
		return db.Write(t.Context(), func(tx *store.Tx) error {
			for _, id := range ids {
				if err := log.Touch(tx, Member, id); err != nil {
					return err
				}
			}
			return nil
		})
	}
	check(t, touch("a", "b", "c"))
	check(t, touch("a"))
	next := log.Next()
	if err := touch("d", ""); err == nil {
		t.Fatal("touched nothing")
	}
	select {
	case <-next:
		t.Fatal("woken by a rollback")
	default:
	}
	var got []Change
	var head int64
	read := func(after int64, limit int) string {
		check(t, db.Read(t.Context(), func(tx *store.Tx) (err error) {
			head, err = log.Head(tx)
			check(t, err)
			got, err = log.Changes(tx, after, limit)
			return err
		}))
		var ids string
		for _, c := range got {
			ids += c.ID
		}
		return ids
	}
	if ids := read(0, 10); ids != "bca" || head != 4 || got[2].Number != head {
		t.Fatal(got, head)
	}
	if ids := read(got[0].Number, 1); ids != "c" {
		t.Fatal(got)
	}
	if ids := read(head, 10); ids != "" {
		t.Fatal(got)
	}

	// TouchMember records the project, keeps it across bare Touch, and does not wake journal waiters.
	journal, next := log.NextJournal(), log.Next()
	check(t, db.Write(t.Context(), func(tx *store.Tx) error {
		return log.TouchMember(tx, "pr-1", "mb-1")
	}))
	<-next
	select {
	case <-journal:
		t.Fatal("change write woke journal waiters")
	default:
	}
	if ids := read(head, 10); ids != "mb-1" || got[0].Project != "pr-1" {
		t.Fatal(got)
	}
	check(t, touch("mb-1"))
	if ids := read(head-1, 10); ids != "mb-1" || got[0].Project != "pr-1" {
		t.Fatal("bare touch cleared project:", got)
	}
}
