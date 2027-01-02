package messages

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/internal/link/linktest"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func want(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("got %v, want %v", err, target)
	}
}

func receive[T any](t *testing.T, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal("nothing happened")
		panic("unreachable")
	}
}

// office is a project whose agents run with a scripted model. Their only tool is
// send_message.
type office struct {
	t                                         *testing.T
	db                                        *store.DB
	accounts                                  *accounts.Service
	loop                                      *loop.Service
	s                                         *Service
	turns                                     chan *scripted.Turn
	state                                     string
	machines                                  *machines.Service
	disks                                     map[id.Host]*disk
	people                                    *team.Service
	project                                   team.NewProject
	person, manager, member, helper, stranger team.Subject
}

func newOffice(t *testing.T) *office {
	t.Helper()
	o := &office{t: t, turns: make(chan *scripted.Turn, 10), disks: map[id.Host]*disk{}}
	o.db = storetest.Open(t, events.Schema, accounts.Schema, hosts.Schema, places.Schema, machines.Schema, team.Schema, loop.Schema, Schema)
	log := events.New()
	model := scripted.New(func(x *scripted.Turn) { o.turns <- x })
	o.accounts = accounts.New(o.db, log, map[string]accounts.Factory{"scripted": model.Open})
	a, err := o.accounts.Register(t.Context(), "scripted", "Test", storetest.Dir(t))
	check(t, err)
	o.loop, err = loop.New(t.Context(), o.db, log, o.accounts)
	check(t, err)
	o.state = storetest.Dir(t)
	o.machines = machines.New(o.db, log, o, placestest.Config())
	o.s, err = Open(t.Context(), o.db, log, o.loop, o.machines, o.state)
	check(t, err)
	o.people = team.New(log)
	people := o.people
	choice := accounts.Choice{Account: a.ID, Model: scripted.Model}
	member := func(name string) team.NewMember {
		return team.NewMember{Name: name, Machine: id.New[id.Machine](), Choice: choice}
	}
	check(t, o.write(func(tx *store.Tx) (err error) {
		n := team.NewProject{Name: "Test", Grants: accounts.Grants{a.ID: {scripted.Model: {}}}, Manager: member("")}
		o.project = n
		o.project.Manager.Machine = id.New[id.Machine]()
		if o.manager, err = people.CreateProject(tx, n); err != nil {
			return err
		}
		if o.person, err = team.Resolve(tx, team.Owner(o.manager.Project)); err != nil {
			return err
		}
		if o.member, err = people.CreateMember(tx, o.person, member("Ada")); err != nil {
			return err
		}
		if o.stranger, err = people.CreateMember(tx, o.person, member("Bob")); err != nil {
			return err
		}
		if o.helper, err = people.CreateSubagent(tx, o.member, team.NewSubagent{Name: "helper"}); err != nil {
			return err
		}
		for _, who := range []team.Subject{o.manager, o.member, o.stranger} {
			o.disks[id.Host(who.Agent)] = &disk{Machine: new(linktest.Machine), root: t.TempDir()}
			if err := o.machines.AttachAt(tx, who.Machine, id.Host(who.Agent)); err != nil {
				return err
			}
		}
		return nil
	}))
	return o
}

func (o *office) run() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := o.loop.Run(ctx, o); err != nil {
			o.t.Error(err)
		}
	}()
	o.t.Cleanup(func() { cancel(); o.accounts.Close(); <-done })
}

func (o *office) write(fn func(*store.Tx) error) error { return o.db.Write(o.t.Context(), fn) }

func (o *office) send(d Draft) (m Message, err error) {
	err = o.write(func(tx *store.Tx) error { m, err = o.s.Append(tx, d); return err })
	return m, err
}

func (o *office) must(from team.Subject, to, content string) Message {
	o.t.Helper()
	m, err := o.send(Draft{From: from, To: to, Content: content, Key: string(id.New[id.Input]())})
	check(o.t, err)
	return m
}

func (o *office) inputs(a team.Subject) (all []loop.Received) {
	o.t.Helper()
	check(o.t, o.db.Read(o.t.Context(), func(tx *store.Tx) (err error) { all, err = o.loop.Inputs(tx, a.Agent, 0, 100); return err }))
	return all
}

func (o *office) Definitions(team.Subject) []provider.Tool {
	return []provider.Tool{{Name: "send_message", InputSchema: json.RawMessage(`{"type":"object"}`)}}
}

func (o *office) Call(ctx context.Context, at loop.Attempt, c provider.ToolCall, _ <-chan struct{}) (provider.ToolResult, error) {
	var d Draft
	if err := json.Unmarshal(c.Arguments, &d); err != nil {
		return provider.ToolResult{}, err
	}
	d.From, d.Key = at.Subject, Key(at.Run, c.ID)
	if err := o.db.Write(ctx, func(tx *store.Tx) error { _, err := o.s.Append(tx, d); return err }); err != nil {
		return provider.ToolResult{}, err
	}
	<-ctx.Done() // The answer never arrives.
	return provider.ToolResult{}, ctx.Err()
}

func (*office) SaveTranscript(_ context.Context, _ team.Subject, write func(io.Writer) error) error {
	return write(io.Discard)
}

func (o *office) Evidence(ctx context.Context, at loop.Attempt, c provider.ToolCall) (e loop.Evidence, err error) {
	err = o.db.Read(ctx, func(tx *store.Tx) error {
		m, ok, err := Sent(tx, at.Subject, Key(at.Run, c.ID))
		if ok {
			e = loop.Evidence("already delivered as " + m.Ref())
		}
		return err
	})
	return e, err
}

func TestAppend(t *testing.T) {
	o := newOffice(t)
	first := o.must(o.person, "manager", "Hello,\n  Manager")
	d := Draft{From: o.manager, To: "human", Content: "Hi", ReplyTo: first.Ref(), Key: "k1"}
	reply, err := o.send(d)
	check(t, err)
	again, err := o.send(d)
	check(t, err)
	if !reflect.DeepEqual(reply, again) || reply.ReplyTo != first.Number || reply.Excerpt != "Hello, Manager" || reply.Member != o.manager.Member || reply.Delivery != team.ToHuman {
		t.Fatal(reply, again)
	}
	d.Content = "Something else"
	_, err = o.send(d)
	want(t, err, problem.Conflict)
	// Another sender may use the same key.
	d.From, d.ReplyTo = o.member, ""
	_, err = o.send(d)
	check(t, err)

	task := o.must(o.manager, string(o.member.Member), "Please look")
	check(t, o.db.Read(t.Context(), func(tx *store.Tx) error {
		all, more, err := After(tx, o.manager.Member, 0)
		if more || !reflect.DeepEqual(all, []Message{first, reply}) {
			t.Fatal(all)
		}
		return err
	}))
	check(t, o.db.Read(t.Context(), func(tx *store.Tx) error {
		var sender id.Agent // An automation must not react to its own message.
		err := tx.QueryRow(`SELECT sender FROM journal WHERE json_extract(data, '$.id')=?`, task.Ref()).Scan(&sender)
		if sender != o.manager.Agent {
			t.Fatal(sender)
		}
		return err
	}))
	if in := o.inputs(o.member); len(in) != 1 || in[0].Key != string(task.ID) || in[0].From != "manager" || in[0].Delivery != team.Direct || in[0].Ref != task.Ref() {
		t.Fatal(in)
	}
	for what, tc := range map[string]struct {
		d    Draft
		want problem.Kind
	}{
		"no key":                       {Draft{From: o.member, To: "manager", Content: "x"}, problem.Invalid},
		"no text":                      {Draft{From: o.member, To: "manager", Content: " ", Key: "a"}, problem.Invalid},
		"too long":                     {Draft{From: o.member, To: "manager", Content: strings.Repeat("x", maxContent+1), Key: "a"}, problem.TooLarge},
		"to another member":            {Draft{From: o.member, To: string(o.stranger.Member), Content: "x", Key: "a"}, problem.NotFound},
		"reply to a message of others": {Draft{From: o.member, To: "manager", Content: "x", ReplyTo: first.Ref(), Key: "a"}, problem.NotFound},
		"reply to nonsense":            {Draft{From: o.member, To: "manager", Content: "x", ReplyTo: "m01", Key: "a"}, problem.NotFound},
	} {
		if _, err := o.send(tc.d); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if len(o.inputs(o.manager)) != 1 {
		t.Fatal("a refused message was delivered")
	}
}

// A retry may use another address of the same recipient, but a name that belongs to
// somebody else by now is another request.
func TestReplayRecipient(t *testing.T) {
	o := newOffice(t)
	d := Draft{From: o.member, To: "helper", Content: "Look", Key: "k"}
	first, err := o.send(d)
	check(t, err)
	same := func(to string) {
		t.Helper()
		d.To = to
		if again, err := o.send(d); err != nil || !reflect.DeepEqual(first, again) {
			t.Fatal(again, err)
		}
	}
	same(string(o.helper.Agent))
	for _, to := range []string{"manager", "self", "human"} {
		d.To = to
		_, err = o.send(d)
		want(t, err, problem.Conflict)
	}
	var next team.Subject
	check(t, o.write(func(tx *store.Tx) (err error) {
		if _, err = tx.Exec(`UPDATE agents SET name='old' WHERE id=?`, o.helper.Agent); err != nil {
			return err
		}
		next, err = o.people.CreateSubagent(tx, o.member, team.NewSubagent{Name: "helper"})
		return err
	}))
	d.To = "helper"
	_, err = o.send(d)
	want(t, err, problem.Conflict)
	same("old")
	same(string(o.helper.Agent))
	if len(o.inputs(o.helper)) != 1 || len(o.inputs(next)) != 0 || len(o.inputs(o.manager)) != 0 {
		t.Fatal("a retry woke somebody")
	}
}

// The recipient sees who wrote, as it was then, and how to answer.
func TestMessageStartBlocks(t *testing.T) {
	o := newOffice(t)
	report := o.must(o.member, "manager", "Ready 🟢")
	check(t, o.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE members SET name='Renamed' WHERE id=?`, o.member.Member)
		return err
	}))
	o.must(o.person, "manager", "Stop")
	o.must(o.person, "manager", "Stop")
	pending := o.inputs(o.manager)
	o.run()
	x := receive(t, o.turns)
	blocks, err := x.Request.Layout.Split(x.Request.Input, nil)
	check(t, err)
	if len(blocks) != 3 || len(pending) != 3 || pending[1].Ref == pending[2].Ref {
		t.Fatal(x.Request.Input)
	}
	if !strings.HasPrefix(blocks[0].Text, `<message from="`+string(o.member.Member)+`" name="Ada" id="`+report.Ref()+`" time="`) {
		t.Fatal(blocks[0].Text)
	}
	for _, in := range pending {
		if strings.Contains(x.Request.Input, in.Key) {
			t.Fatal("the model sees an internal ID")
		}
	}
	x.Finish("done")
}

// The report of a subagent is steered into the turn of its parent.
func TestDelegationSingleSteer(t *testing.T) {
	o := newOffice(t)
	o.run()
	o.must(o.person, string(o.member.Member), "Start")
	x := receive(t, o.turns)
	report := o.must(o.helper, "parent", "result")
	s := receive(t, x.Steers)
	if !strings.Contains(s.Text, `from="`+string(o.helper.Agent)+`" name="helper" id="`+report.Ref()+`"`) || s.MessageID != string(report.ID) {
		t.Fatal(s)
	}
	x.Record(s)
	x.Finish("ok")
	for range 5000 {
		if in := o.inputs(o.member); in[1].State == loop.Delivered {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal(o.inputs(o.member))
}

// A turn is interrupted after its message went out. The model learns that, and
// recovery does not send it again.
func TestRecoveryMessage(t *testing.T) {
	o := newOffice(t)
	o.run()
	o.must(o.person, string(o.member.Member), "Tell your helper")
	x := receive(t, o.turns)
	go x.Call(provider.ToolCall{ID: "c1", Name: "send_message", Arguments: json.RawMessage(`{"To":"helper","Content":"hello"}`)})
	helper := receive(t, o.turns) // It has the message.
	helper.Finish("thanks")
	check(t, o.write(func(tx *store.Tx) error { return o.loop.Interrupt(tx, []id.Run{id.Run(x.Request.RunID)}) }))
	y := receive(t, o.turns)
	if !strings.Contains(y.Request.Input, "already delivered as m2") {
		t.Fatal(y.Request.Input)
	}
	y.Finish("done")
	if in := o.inputs(o.helper); len(in) != 1 || in[0].From != "parent" {
		t.Fatal(in)
	}
}

func TestUnreadsBatch(t *testing.T) {
	o := newOffice(t)
	m1 := o.must(o.member, "human", "from member")
	_ = o.must(o.manager, "human", "from manager")
	check(t, o.db.Read(t.Context(), func(tx *store.Tx) error {
		empty, err := Unreads(tx, nil)
		if err != nil || len(empty) != 0 {
			t.Fatalf("empty Unreads: %v %v", empty, err)
		}
		got, err := Unreads(tx, []id.Member{o.member.Member, o.manager.Member, "mb-unknown"})
		if err != nil {
			return err
		}
		for _, m := range []id.Member{o.member.Member, o.manager.Member} {
			want, err := Unread(tx, m)
			if err != nil || got[m] != want || want == 0 {
				t.Fatalf("member %s: got %d, want %d (err=%v)", m, got[m], want, err)
			}
		}
		if got["mb-unknown"] != 0 {
			t.Fatalf("unknown member unread: %d", got["mb-unknown"])
		}
		return nil
	}))
	check(t, o.write(func(tx *store.Tx) error { return o.s.MarkRead(tx, o.member.Member, m1.Number) }))
	check(t, o.db.Read(t.Context(), func(tx *store.Tx) error {
		got, err := Unreads(tx, []id.Member{o.member.Member, o.manager.Member})
		if err != nil {
			return err
		}
		if got[o.member.Member] != 0 || got[o.manager.Member] == 0 {
			t.Fatalf("after MarkRead: %+v", got)
		}
		return nil
	}))
}

// Only what the agent itself sent to the owner answers the owner.
func TestReminder(t *testing.T) {
	o := newOffice(t)
	o.loop.ToldHuman = ToldHuman
	o.loop.Background = func(*store.Tx, id.Agent) (time.Time, error) { return time.Time{}, nil }
	o.run()
	question := o.must(o.person, string(o.member.Member), "How far is it?")
	x := receive(t, o.turns)
	time.Sleep(3 * time.Millisecond) // An answer never comes in the same moment.
	o.must(o.member, "manager", "42 km")
	o.must(o.stranger, "human", "Hello")
	manager := receive(t, o.turns)
	x.Finish("42 km")
	y := receive(t, o.turns)
	if !strings.Contains(y.Request.Input, "since "+question.Ref()+" reached you") {
		t.Fatal(y.Request.Input)
	}
	o.must(o.member, "human", "42 km")
	y.Finish("Sent")
	manager.Finish("Noted")

	o.must(o.person, string(o.member.Member), "And back?")
	x = receive(t, o.turns)
	time.Sleep(3 * time.Millisecond)
	o.must(o.member, "human", "The same")
	x.Finish("Sent")
	o.must(o.person, string(o.member.Member), "Thanks")
	if x = receive(t, o.turns); strings.Contains(x.Request.Input, "<system") {
		t.Fatal(x.Request.Input)
	}
}
