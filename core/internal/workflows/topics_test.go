package workflows

import (
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// topic says since when a member is a topic.
func (d *desk) topic(m id.Member) (since time.Time) {
	d.t.Helper()
	check(d.t, d.DB.Read(d.t.Context(), func(tx *store.Tx) error {
		f, err := team.FindMember(tx, d.member.Project, m)
		since = f.Topic
		return err
	}))
	return since
}

func (d *desk) send(from team.Subject, to, key string) messages.Message {
	d.t.Helper()
	var m messages.Message
	check(d.t, d.write(func(tx *store.Tx) (err error) {
		m, err = d.Deliver(tx, messages.Draft{From: from, To: to, Content: "Hello", Key: key})
		return err
	}))
	return m
}

func (d *desk) people() (owner, manager team.Subject) {
	d.t.Helper()
	check(d.t, d.DB.Read(d.t.Context(), func(tx *store.Tx) (err error) {
		if owner, err = team.Resolve(tx, team.Owner(d.member.Project)); err != nil {
			return err
		}
		manager, err = team.Primary(tx, d.member.Project, "")
		return err
	}))
	return owner, manager
}

func TestMessagesMakeTopics(t *testing.T) {
	d := newDesk(t)
	_, manager := d.people()
	ada := d.member.Member
	drop := func() {
		t.Helper()
		check(t, d.write(func(tx *store.Tx) error { return d.Team.DropTopic(tx, d.member) }))
		if !d.topic(ada).IsZero() {
			t.Fatal("still a topic")
		}
	}
	d.send(manager, string(ada), "1")
	d.send(d.member, "manager", "2")
	d.send(d.member, string(d.a.Agent), "3")
	d.send(manager, "human", "4")
	if !d.topic(ada).IsZero() || !d.topic(manager.Member).IsZero() {
		t.Fatal("a topic without the owner")
	}

	// It writes to the owner, and keeps its place afterwards.
	told := d.send(d.member, "human", "5")
	d.send(d.member, "human", "6")
	if _, err := d.owner("7", nil); err != nil || !d.topic(ada).Equal(told.At) {
		t.Fatal(d.topic(ada), told.At, err)
	}
	drop()
	// A retry of an old message is nothing new.
	d.send(d.member, "human", "5")
	if _, err := d.owner("7", nil); err != nil || !d.topic(ada).IsZero() {
		t.Fatal("a retry brought it back", err)
	}
	sent, err := d.owner("8", nil)
	if err != nil || !d.topic(ada).Equal(sent.At) {
		t.Fatal(d.topic(ada), sent.At, err)
	}

	// Writing to an archived member reopens it as a topic. The Manager only reopens it.
	archive := func() {
		t.Helper()
		check(t, d.write(func(tx *store.Tx) error { return Members{Mail: d.Mail, Machines: d.machines}.Archive(tx, d.member) }))
	}
	archive()
	d.send(manager, string(ada), "9")
	if !d.topic(ada).IsZero() {
		t.Fatal("the Manager made it a topic")
	}
	archive()
	if sent, err = d.owner("10", nil); err != nil || !d.topic(ada).Equal(sent.At) {
		t.Fatal(d.topic(ada), sent.At, err)
	}
}

func TestDecideTopics(t *testing.T) {
	d := newDesk(t)
	owner, manager := d.people()
	members := map[string]team.Subject{}
	for _, name := range []string{"written to", "unread", "read", "only the Manager", "archived", "dropped"} {
		check(t, d.write(func(tx *store.Tx) (err error) {
			choice, _, _, err := team.Assignment(tx, d.member.Agent)
			if err != nil {
				return err
			}
			members[name], err = d.Team.CreateMember(tx, manager, team.NewMember{Name: name, Machine: id.New[id.Machine](), Choice: choice})
			return err
		}))
	}
	to := func(name string) string { return string(members[name].Member) }
	d.send(manager, to("written to"), "a")
	first := d.send(owner, to("written to"), "b")
	d.send(owner, to("written to"), "c")
	unread := d.send(members["unread"], "human", "d")
	read := d.send(members["read"], "human", "e")
	d.send(manager, to("only the Manager"), "f")
	d.send(owner, to("archived"), "g")
	d.send(members["archived"], "human", "h")
	d.send(owner, to("dropped"), "i")
	check(t, d.write(func(tx *store.Tx) error {
		if err := d.Messages.MarkRead(tx, read.Member, read.Number); err != nil {
			return err
		}
		if err := d.Team.SetArchived(tx, members["archived"].Agent, true); err != nil {
			return err
		}
		// As a release without topics leaves them.
		if _, err := tx.Exec(`UPDATE members SET topic_since=NULL`); err != nil {
			return err
		}
		return d.Team.DropTopic(tx, members["dropped"])
	}))
	for range 2 { // And the next start.
		check(t, d.DecideTopics(t.Context()))
		for name, want := range map[string]time.Time{"written to": first.At, "unread": unread.At, "read": {}, "only the Manager": {}, "archived": {}, "dropped": {}} {
			if got := d.topic(members[name].Member); !got.Equal(want) {
				t.Errorf("%s: topic since %v, want %v", name, got, want)
			}
		}
	}
	if !d.topic(manager.Member).IsZero() {
		t.Error("the Manager is a topic")
	}
}
