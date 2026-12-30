package messages

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// deliver runs the deliveries until stop is called.
func (o *office) deliver() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = o.s.Run(ctx) }()
	stop = func() { cancel(); <-done }
	o.t.Cleanup(stop)
	return stop
}

func (o *office) settled(who team.Subject) {
	o.t.Helper()
	ctx, cancel := context.WithTimeout(o.t.Context(), 10*time.Second)
	defer cancel()
	check(o.t, o.s.Settled(ctx, who.Agent))
}

func (o *office) waiting(who team.Subject) {
	o.t.Helper()
	ctx, cancel := context.WithTimeout(o.t.Context(), 50*time.Millisecond)
	defer cancel()
	want(o.t, o.s.Settled(ctx, who.Agent), context.DeadlineExceeded)
}

// setUp changes the state of a Machine as its setup does.
func (o *office) setUp(who team.Subject, state string) {
	o.t.Helper()
	check(o.t, o.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE machines SET state=? WHERE id=?`, state, who.Machine)
		return errors.Join(err, o.s.log.Touch(tx, events.Machine, string(who.Machine)))
	}))
}

// from sends files of an agent, as workflows does.
func (o *office) from(who team.Subject, to, key string, paths ...string) (Message, error) {
	o.t.Helper()
	d := Draft{From: who, To: to, Content: "Files", Key: key, Attachments: paths}
	d.Files = o.s.Capture(o.t.Context(), d)
	m, err := o.send(d)
	check(o.t, o.s.Discard(o.t.Context(), d.Files))
	return m, err
}

// The files wait for the Machine. Core stops after it has copied them and before it
// knows. The agent has changed one by then, which must not be undone.
func TestDelivery(t *testing.T) {
	o := newOffice(t)
	o.setUp(o.manager, "setting_up")
	m, err := o.attach("k", o.upload("Plan.txt", "one"), o.upload("plan.txt", "two"), o.upload("c", "three"))
	check(t, err)
	paths := m.Paths()
	if len(paths) != 3 || !strings.HasPrefix(paths[0], "~/.agent/attachments/") || !strings.HasSuffix(paths[0], "/1/Plan.txt") || !strings.HasSuffix(paths[1], "/2/plan.txt") {
		t.Fatal(paths)
	}
	if in := o.inputs(o.manager); len(in) != 1 || !slices.Equal(in[0].Attachments, paths) {
		t.Fatal(in)
	}
	stop := o.deliver()
	o.waiting(o.manager)

	reached, release := faulttest.Block(t, "messages/delivery/copied")
	o.setUp(o.manager, "attached")
	receive(t, reached)
	d := o.disk(o.manager)
	if d.read(t, paths[0]) != "one" || d.read(t, paths[1]) != "two" || d.read(t, paths[2]) != "three" {
		t.Fatal("wrong contents")
	}
	d.write(t, paths[0], "mine")
	stopped := make(chan struct{})
	go func() { defer close(stopped); stop() }()
	time.Sleep(20 * time.Millisecond) // Core is stopping before the end can be saved.
	release()
	receive(t, stopped)
	o.waiting(o.manager)

	o.deliver()
	o.settled(o.manager)
	if d.read(t, paths[0]) != "mine" || len(o.inputs(o.manager)) != 1 {
		t.Fatal("delivered again")
	}
}

// The agent learns once that files are missing, and can get them later.
func TestDeliveryFails(t *testing.T) {
	o := newOffice(t)
	d := o.disk(o.manager)
	d.before = func(op, path string) error {
		if op == "write" && strings.HasSuffix(path, "/b") {
			return errors.New("disk full")
		}
		return nil
	}
	m, err := o.attach("k", o.upload("a", "one"), o.upload("b", "two"))
	check(t, err)
	o.deliver()
	o.settled(o.manager)
	in := o.inputs(o.manager)
	if len(in) != 2 || in[1].Kind != loop.KindSystem || in[1].Delivery != team.Notice || !strings.Contains(in[1].Text, "tools message download "+m.Ref()+" ") {
		t.Fatal(in)
	}
	if left, err := os.ReadDir(d.path(inbox)); err != nil || len(left) != 0 {
		t.Fatal("half a delivery", left, err)
	}

	_, err = o.s.Fetch(t.Context(), o.manager, m.Ref(), "~/again")
	if err == nil {
		t.Fatal("the disk is still full")
	}
	d.before = nil
	paths, err := o.s.Fetch(t.Context(), o.manager, m.Ref(), "~/again/")
	check(t, err)
	if !slices.Equal(paths, []string{"~/again/a", "~/again/b"}) || d.read(t, paths[1]) != "two" {
		t.Fatal(paths)
	}
	d.write(t, "~/again/b", "mine")
	_, err = o.s.Fetch(t.Context(), o.manager, m.Ref(), "~/again")
	want(t, err, ErrDestination)
	if d.read(t, "~/again/b") != "mine" {
		t.Fatal("overwritten")
	}
	_, err = o.s.Fetch(t.Context(), o.member, m.Ref(), "~/again")
	want(t, err, problem.NotFound)
	for _, dir := range []string{"again", "~", "/", "~/.."} {
		_, err = o.s.Fetch(t.Context(), o.manager, m.Ref(), dir)
		want(t, err, problem.Invalid)
	}
}

// One Machine that does not answer holds up nobody else.
func TestDeliveryOffline(t *testing.T) {
	o := newOffice(t)
	o.disk(o.manager).SetOnline(false)
	_, err := o.attach("k", o.upload("a", "one"))
	check(t, err)
	o.disk(o.member).write(t, "~/b", "two")
	o.deliver()
	m, err := o.from(o.member, "helper", "b", "~/b")
	check(t, err)
	o.settled(o.helper)
	if o.disk(o.member).read(t, m.Paths()[0]) != "two" {
		t.Fatal("not delivered")
	}
	o.waiting(o.manager)
	o.disk(o.manager).SetOnline(true)
	o.settled(o.manager)
}

func TestCapture(t *testing.T) {
	o := newOffice(t)
	d := o.disk(o.member)
	d.write(t, "~/book/.git/config", "hidden")
	d.write(t, "~/book/page", "draft")
	check(t, os.Mkdir(d.path("~/book/empty"), 0700))
	d.write(t, "~/note", "note")
	first, err := o.from(o.member, "manager", "k", "~/book/", d.path("~/note"))
	check(t, err)
	if a := first.Attachments; len(a) != 2 || a[0].Name != "book" || a[0].Kind != Directory || a[1].Name != "note" || a[1].Kind != File || a[1].Size != 4 {
		t.Fatal(a)
	}
	o.deliver()
	o.settled(o.manager)
	to, paths := o.disk(o.manager), first.Paths()
	if to.read(t, paths[0]+"/page") != "draft" || to.read(t, paths[0]+"/.git/config") != "hidden" || to.read(t, paths[1]) != "note" {
		t.Fatal("wrong contents")
	}
	if i, err := os.Stat(to.path(paths[0] + "/empty")); err != nil || !i.IsDir() {
		t.Fatal("no empty directory", err)
	}

	// A retry reads nothing, so it does not matter what has become of the files.
	check(t, os.RemoveAll(d.path("~/book")))
	d.SetOnline(false)
	again, err := o.from(o.member, "manager", "k", "~/book/", d.path("~/note"))
	check(t, err)
	if again.ID != first.ID || len(again.Attachments) != 2 {
		t.Fatal(again)
	}
	_, err = o.from(o.member, "manager", "k", "~/note")
	want(t, err, problem.Conflict)
	_, err = o.from(o.member, "manager", "k", make([]string, maxAttachments+1)...)
	want(t, err, problem.Conflict)
	d.SetOnline(true)

	// What cannot be sent leaves nothing behind.
	kept := len(o.stored())
	check(t, os.Symlink(d.path("~/note"), d.path("~/alias")))
	d.write(t, "~/tree/file", "x")
	check(t, os.Symlink("/etc", d.path("~/tree/link")))
	for _, bad := range []string{"~/missing", "~/alias", "~/tree", "note", "~", "~/.."} {
		_, err = o.from(o.member, "manager", "bad", "~/note", bad)
		want(t, err, ErrCapture)
	}
	d.before = func(op, path string) error {
		if op == "open" {
			d.write(t, path, "longer than before")
		}
		return nil
	}
	_, err = o.from(o.member, "manager", "changing", "~/note")
	want(t, err, ErrCapture)
	d.before = nil
	_, err = o.from(o.member, "nobody", "refused", "~/note")
	want(t, err, problem.NotFound)
	if n := len(o.stored()); n != kept {
		t.Fatal(n, kept)
	}
}

// Files that are on their way outlive the member that has sent them, but not the
// one that should get them.
func TestDeliveryOutlivesSender(t *testing.T) {
	o := newOffice(t)
	o.disk(o.member).write(t, "~/a", "result")
	o.setUp(o.manager, "setting_up")
	out, err := o.from(o.member, "manager", "k", "~/a")
	check(t, err)
	remove := func(m id.Member) {
		check(t, o.write(func(tx *store.Tx) error { _, err := tx.Exec(`DELETE FROM members WHERE id=?`, m); return err }))
		check(t, o.s.files.sweep(t.Context(), time.Now()))
	}
	remove(o.member.Member)
	if len(o.stored()) != 1 {
		t.Fatal("lost")
	}
	o.setUp(o.manager, "attached")
	o.deliver()
	o.settled(o.manager)
	if o.disk(o.manager).read(t, out.Paths()[0]) != "result" {
		t.Fatal("not delivered")
	}
	check(t, o.s.files.sweep(t.Context(), time.Now()))
	if len(o.stored()) != 0 {
		t.Fatal("kept for nobody")
	}
}
