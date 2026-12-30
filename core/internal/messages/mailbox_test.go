package messages

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func (o *office) list(who team.Subject, f Filter) (list []Message) {
	o.t.Helper()
	check(o.t, o.db.Read(o.t.Context(), func(tx *store.Tx) (err error) { list, err = List(tx, who, f); return err }))
	return list
}

func (o *office) get(who team.Subject, ref string) (m Message, err error) {
	err = o.db.Read(o.t.Context(), func(tx *store.Tx) (err error) { m, err = Get(tx, who, ref); return err })
	return m, err
}

func TestMailbox(t *testing.T) {
	o := newOffice(t)
	if got := o.list(o.manager, Filter{Limit: 20, Newest: true}); len(got) != 0 {
		t.Fatal(got)
	}
	// Matching messages have others between them.
	var asked []int64
	for i := range 25 {
		m := o.must(o.person, "manager", fmt.Sprint("question ", i))
		asked = append(asked, m.Number)
		_, err := o.send(Draft{From: o.manager, To: "human", Content: "ack", ReplyTo: m.Ref(), Key: fmt.Sprint(i)})
		check(t, err)
	}
	if got := o.list(o.manager, Filter{Limit: 20, Newest: true}); len(got) != 20 || got[0].Number != asked[15] || got[19].ReplyTo != asked[24] {
		t.Fatal("wrong default", got)
	}
	page := o.list(o.manager, Filter{Limit: 20, After: asked[0], From: "human"})
	if len(page) != 20 || page[0].Number != asked[1] || page[19].Number != asked[20] {
		t.Fatal("polling skipped messages", page)
	}
	if rest := o.list(o.manager, Filter{Limit: 20, After: page[19].Number, From: "human"}); len(rest) != 4 || rest[3].Number != asked[24] {
		t.Fatal(rest)
	}
	got := o.list(o.manager, Filter{Limit: 2, Newest: true, After: asked[0], With: "human", From: "self", To: "human"})
	if len(got) != 2 || got[0].ReplyTo != asked[23] || got[1].ReplyTo != asked[24] {
		t.Fatal("filtered after the limit", got)
	}

	body := "  # Update\n\n" + strings.Repeat("🌙", 250) + "  "
	long := o.must(o.person, "manager", body)
	if p := o.list(o.manager, Filter{Limit: 1, Newest: true})[0].Content; utf8.RuneCountInString(p) != 240 || !strings.HasPrefix(p, "# Update 🌙") || !strings.HasSuffix(p, "…") {
		t.Fatal(p)
	}
	full := o.list(o.manager, Filter{Limit: 1, Newest: true, Full: true})
	one, err := o.get(o.manager, long.Ref())
	check(t, err)
	if full[0].Content != body || one.Content != body {
		t.Fatal(full, one)
	}
	// Whole messages stop at a size, but previews of the same ones do not.
	for range 3 {
		o.must(o.person, "manager", strings.Repeat("x", 1<<20))
	}
	if a, b := o.list(o.manager, Filter{Limit: 3, Newest: true, Full: true}), o.list(o.manager, Filter{Limit: 3, Newest: true}); len(a) != 2 || len(b) != 3 || a[1].Number != b[2].Number {
		t.Fatal(len(a), len(b))
	}
}

// Everybody sees only what they sent or got, under the names that they use.
func TestMailboxOfOthers(t *testing.T) {
	o := newOffice(t)
	down, up := o.must(o.member, "helper", "look"), o.must(o.helper, "parent", "found")
	self := o.must(o.member, "self", "later")
	for _, f := range []Filter{{With: "helper"}, {With: string(o.helper.Agent)}} {
		f.Limit = 20
		if got := o.list(o.member, f); len(got) != 2 || got[0].ID != down.ID || got[1].ID != up.ID {
			t.Fatal(f, got)
		}
	}
	if got := o.list(o.helper, Filter{Limit: 20, With: "parent"}); len(got) != 2 {
		t.Fatal(got)
	}
	if got := o.list(o.member, Filter{Limit: 20, With: "self"}); len(got) != 1 || got[0].ID != self.ID {
		t.Fatal(got)
	}
	if got := o.list(o.member, Filter{Limit: 20, With: string(id.New[id.Automation]())}); len(got) != 0 {
		t.Fatal(got)
	}
	for _, who := range []team.Subject{o.manager, o.stranger} {
		_, err := o.get(who, down.Ref())
		want(t, err, problem.NotFound)
		if got := o.list(who, Filter{Limit: 20}); len(got) != 0 {
			t.Fatal(got)
		}
	}
	for _, bad := range []string{"", "1", "m0", "m01", "m-1", "m9223372036854775808", string(down.ID)} {
		_, err := o.get(o.member, bad)
		want(t, err, problem.NotFound)
	}
	err := o.db.Read(t.Context(), func(tx *store.Tx) error { _, err := List(tx, o.member, Filter{Limit: 1, With: "nobody"}); return err })
	want(t, err, problem.NotFound)
}
