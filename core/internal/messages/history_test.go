package messages

import (
	"fmt"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

func numbers(list []Message) string {
	var s []string
	for _, m := range list {
		s = append(s, fmt.Sprint(m.Number))
	}
	return strings.Join(s, " ")
}

func TestPages(t *testing.T) {
	o := newOffice(t)
	ada := o.member.Member
	var all []Message
	for i := range 52 {
		if i%2 == 0 {
			all = append(all, o.must(o.person, string(ada), "x"))
		} else {
			all = append(all, o.must(o.member, "human", "x"))
		}
		o.must(o.manager, string(ada), "not for people")
	}
	at := func(i int) int64 { return all[i].Number }
	for _, tc := range []struct {
		what string
		get  func(*store.Tx, id.Member, int64) ([]Message, bool, error)
		at   int64
		want []Message
		more bool
	}{
		{"latest", Before, 0, all[2:], true},
		{"earlier", Before, at(2), all[:2], false},
		{"beginning", After, 0, all[:50], true},
		{"rest", After, at(49), all[50:], false},
		{"nothing new", After, at(51), nil, false},
	} {
		check(t, o.db.Read(t.Context(), func(tx *store.Tx) error {
			got, more, err := tc.get(tx, ada, tc.at)
			if numbers(got) != numbers(tc.want) || more != tc.more {
				t.Error(tc.what, numbers(got), more)
			}
			return err
		}))
	}
}

// Long messages make a page shorter, but never empty.
func TestPageBudget(t *testing.T) {
	o := newOffice(t)
	small := o.must(o.person, "manager", "x")
	long := o.must(o.person, "manager", strings.Repeat("x", maxContent))
	last := o.must(o.person, "manager", "x")
	check(t, o.db.Read(t.Context(), func(tx *store.Tx) error {
		for after, want := range map[int64][]Message{0: {small}, small.Number: {long}, long.Number: {last}} {
			got, more, err := After(tx, o.manager.Member, after)
			if err != nil || numbers(got) != numbers(want) || more != (after != long.Number) {
				t.Error(after, numbers(got), more, err)
			}
		}
		return nil
	}))
}

func TestReads(t *testing.T) {
	o := newOffice(t)
	ada := o.member.Member
	one, two := o.must(o.member, "human", "one"), o.must(o.member, "human", "two")
	question := o.must(o.person, string(ada), "?")
	report := o.must(o.member, "manager", "for the Manager")
	foreign := o.must(o.stranger, "human", "Bob")
	mark := func(n int64) error {
		return o.write(func(tx *store.Tx) error { return o.s.MarkRead(tx, ada, n) })
	}
	unread := func(want int64) {
		t.Helper()
		check(t, o.db.Read(t.Context(), func(tx *store.Tx) error {
			n, err := Unread(tx, ada)
			if n != want {
				t.Fatalf("got %d, want %d", n, want)
			}
			return err
		}))
	}
	head := func() (n int64) {
		check(t, o.db.Read(t.Context(), func(tx *store.Tx) (err error) { n, err = o.s.log.Head(tx); return err }))
		return n
	}
	unread(two.Number)
	for _, m := range []Message{question, report, foreign, {Number: 999}} {
		want(t, mark(m.Number), problem.Invalid)
	}
	check(t, mark(one.Number))
	unread(two.Number)
	before := head()
	check(t, mark(two.Number))
	if head() == before {
		t.Fatal("other devices do not hear of it")
	}
	unread(0)
	before = head()
	check(t, mark(one.Number)) // Another device is behind.
	unread(0)
	if head() != before {
		t.Fatal("nothing changed")
	}
	unread(o.must(o.member, "human", "three").Number)
}
