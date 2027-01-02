package workflows

import (
	"errors"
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

// previous sends a message as a release without topics does.
func (d *desk) previous(from team.Subject, to, key string) messages.Message {
	d.t.Helper()
	var m messages.Message
	check(d.t, d.write(func(tx *store.Tx) (err error) {
		m, err = d.Messages.Append(tx, messages.Draft{From: from, To: to, Content: "Hello", Key: key})
		return err
	}))
	time.Sleep(2 * time.Millisecond) // Messages and changes are told apart by their time.
	return m
}

func (d *desk) newcomer(name string) (m team.Subject) {
	d.t.Helper()
	_, manager := d.people()
	check(d.t, d.write(func(tx *store.Tx) error {
		choice, _, _, err := team.Assignment(tx, d.member.Agent)
		if err != nil {
			return err
		}
		m, err = d.Team.CreateMember(tx, manager, team.NewMember{Name: name, Machine: id.New[id.Machine](), Choice: choice})
		return err
	}))
	return m
}

// starts checks the topics after Core has started, and that another start changes nothing.
func (d *desk) starts(want map[team.Subject]time.Time) {
	d.t.Helper()
	for range 2 {
		check(d.t, d.DecideTopics(d.t.Context()))
		for who, since := range want {
			if got := d.topic(who.Member); !got.Equal(since) {
				d.t.Errorf("%s: topic since %v, want %v", who.Name, got, since)
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	if d.t.Failed() {
		d.t.FailNow()
	}
}

func TestDecideTopics(t *testing.T) {
	d := newDesk(t)
	owner, manager := d.people()
	archive := func(who team.Subject) { // In the previous release.
		t.Helper()
		check(t, d.write(func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE members SET archived=1 WHERE id=?`, who.Member)
			return err
		}))
	}
	written, unread, read, quiet, archived := d.newcomer("written to"), d.newcomer("unread"), d.newcomer("read"), d.newcomer("only the Manager"), d.newcomer("archived")
	d.previous(manager, string(written.Member), "a")
	first := d.previous(owner, string(written.Member), "b")
	d.previous(owner, string(written.Member), "c")
	news := d.previous(unread, "human", "d")
	old := d.previous(read, "human", "e")
	check(t, d.write(func(tx *store.Tx) error { return d.Messages.MarkRead(tx, old.Member, old.Number) }))
	d.previous(manager, string(quiet.Member), "f")
	d.previous(owner, string(archived.Member), "g")
	d.previous(archived, "human", "h")
	archive(archived)
	d.previous(owner, string(manager.Member), "i")
	d.starts(map[team.Subject]time.Time{written: first.At, unread: news.At, read: {}, quiet: {}, archived: {}, manager: {}})

	// The owner takes one off without reading it, and the Manager reopens another.
	check(t, d.write(func(tx *store.Tx) error {
		gone, err := team.Find(tx, archived.Agent)
		return errors.Join(err, d.Team.DropTopic(tx, unread), d.Reopen(tx, gone))
	}))
	time.Sleep(2 * time.Millisecond)
	d.starts(map[team.Subject]time.Time{written: first.At, unread: {}, read: {}, quiet: {}, archived: {}})

	// The upgrade fails now, so the previous release goes on for a while.
	archive(written)
	d.previous(owner, string(read.Member), "j")
	d.previous(owner, string(read.Member), "k")
	hired := d.newcomer("hired meanwhile")
	hello := d.previous(hired, "human", "l")
	d.previous(manager, string(quiet.Member), "m")
	d.starts(map[team.Subject]time.Time{written: {}, unread: {}, read: old.At, quiet: {}, archived: {}, hired: hello.At})
	back := d.previous(unread, "human", "n")
	d.starts(map[team.Subject]time.Time{unread: back.At})
}
