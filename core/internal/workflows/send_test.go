package workflows

import (
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/automations"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/network"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/resources"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/internal/link"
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

// shop offers its own models. Only scripted.Model can run.
type shop struct {
	*scripted.Provider
	models []string
	check  func() error // Called for every choice that is validated.
	limit  error        // Of every turn, once it is set.
}

func (s *shop) CreateSession(ctx context.Context, c provider.SessionConfig) (provider.Session, error) {
	return s.refuse(s.Provider.CreateSession(ctx, c))
}

func (s *shop) OpenSession(ctx context.Context, key string) (provider.Session, error) {
	return s.refuse(s.Provider.OpenSession(ctx, key))
}

func (s *shop) refuse(x provider.Session, err error) (provider.Session, error) {
	if err == nil && s.limit != nil {
		x = refused{x, s.limit}
	}
	return x, err
}

// refused is a conversation with an account at its limit.
type refused struct {
	provider.Session
	limit error
}

func (r refused) Run(context.Context, provider.RunRequest, provider.Handlers) (provider.Result, error) {
	return provider.Result{}, r.limit
}

func (s *shop) Models(ctx context.Context) (out provider.Catalog, err error) {
	for _, m := range s.models {
		levels := provider.ReasoningCapabilities{Supported: new(true), Levels: []provider.Reasoning{provider.ReasoningLow, provider.ReasoningHigh}}
		out = append(out, provider.Model{Provider: "scripted", ID: m, Name: m, Capabilities: provider.ModelCapabilities{Reasoning: levels}})
	}
	return out, s.check()
}

func (s *shop) ValidateSettings(context.Context, string, provider.Settings) error { return nil }

// desk is a project with a member, who has two subagents, and two accounts.
type desk struct {
	Mail
	t            *testing.T
	turns        chan *scripted.Turn
	old, new     *shop
	one, two     id.Account
	member, a, b team.Subject
	machines     *machines.Service
	disk         disk
}

// disk is a Machine on which every path is a file with the same content.
type disk struct {
	linktest.Machine
	reads int
	read  func() // Runs before a file is read.
}

func (d *disk) Stat(_ context.Context, path string) (link.FileInfo, error) {
	return link.FileInfo{Name: path, Size: 4}, nil
}

func (d *disk) OpenFile(context.Context, string, int64) (io.ReadCloser, error) {
	d.reads++
	if d.read != nil {
		d.read()
	}
	return io.NopCloser(strings.NewReader("text")), nil
}

func (d *desk) Machine(id.Host) (link.Machine, error) { return &d.disk, nil }
func (d *desk) Ready(id.Host) (int64, bool)           { return 1, true }

func newDesk(t *testing.T) *desk {
	t.Helper()
	d := &desk{t: t, turns: make(chan *scripted.Turn, 10)}
	fine := func() error { return nil }
	d.old = &shop{scripted.New(func(x *scripted.Turn) { d.turns <- x }), []string{scripted.Model, "both", "old"}, fine, nil}
	d.new = &shop{scripted.New(func(x *scripted.Turn) { d.turns <- x }), []string{scripted.Model, "both"}, fine, nil}
	homes := map[string]*shop{}
	d.DB = storetest.Open(t, events.Schema, accounts.Schema, team.Schema, loop.Schema, messages.Schema, automations.Schema, hosts.Schema, places.Schema, machines.Schema, network.Schema, resources.Schema)
	d.Log = events.New()
	d.Accounts = accounts.New(d.DB, d.Log, map[string]accounts.Factory{"scripted": func(ctx context.Context, p provider.Profile) (provider.Provider, error) {
		s := homes[p.Home]
		_, err := s.Open(ctx, p)
		return s, err
	}})
	t.Cleanup(func() { d.Accounts.Close() })
	register := func(s *shop) id.Account {
		home := storetest.Dir(t)
		homes[home] = s
		a, err := d.Accounts.Register(t.Context(), "scripted", "Test", home)
		check(t, err)
		return a.ID
	}
	d.one, d.two = register(d.old), register(d.new)
	d.Team = team.New(d.Log)
	d.machines = machines.New(d.DB, d.Log, d, placestest.Config())
	var err error
	d.Loop, err = loop.New(t.Context(), d.DB, d.Log, d.Accounts)
	check(t, err)
	d.Messages, err = messages.Open(t.Context(), d.DB, d.Log, d.Loop, d.machines, storetest.Dir(t))
	check(t, err)
	d.Automations = automations.New(d.DB, d.Log, d.Messages, nil, d.machines.Ready)
	member := team.NewMember{Choice: accounts.Choice{Account: d.one, Model: scripted.Model}}
	grants := accounts.Grants{d.one: {scripted.Model: {}, "both": {}, "old": {}}, d.two: {scripted.Model: {}, "both": {}, "old": {}}}
	check(t, d.write(func(tx *store.Tx) error {
		var err error
		if member.Machine, err = d.machines.Attach(tx, id.New[id.Host]()); err != nil {
			return err
		}
		manager, err := d.Team.CreateProject(tx, team.NewProject{Name: "Test", Grants: grants, Manager: member})
		if err != nil {
			return err
		}
		member.Name, member.Machine = "Ada", id.New[id.Machine]()
		if d.member, err = d.Team.CreateMember(tx, manager, member); err != nil {
			return err
		}
		if d.a, err = d.Team.CreateSubagent(tx, d.member, team.NewSubagent{Name: "a", Choice: accounts.Choice{Account: d.one, Model: "both"}}); err != nil {
			return err
		}
		if d.b, err = d.Team.CreateSubagent(tx, d.member, team.NewSubagent{Name: "b", Choice: accounts.Choice{Account: d.one, Model: "old"}}); err != nil {
			return err
		}
		return d.machines.AttachAt(tx, d.member.Machine, "host")
	}))
	return d
}

func (d *desk) write(fn func(*store.Tx) error) error { return d.DB.Write(d.t.Context(), fn) }

func (d *desk) owner(key string, c *Change) (messages.Message, error) {
	return d.SendOwner(d.t.Context(), OwnerMessage{Project: d.member.Project, To: d.member.Member, Key: key, Content: "Go on", Change: c})
}

// models are those of the member and, sorted, of its subagents, after the account.
func (d *desk) models() string {
	d.t.Helper()
	var out []string
	check(d.t, d.DB.Read(d.t.Context(), func(tx *store.Tx) error {
		list, _, err := team.Selections(tx, d.member.Member)
		for _, s := range list {
			if len(out) == 0 {
				out = append(out, map[id.Account]string{d.one: "one", d.two: "two"}[s.Choice.Account])
			}
			out = append(out, s.Choice.Model)
		}
		return err
	}))
	slices.Sort(out[2:])
	return strings.Join(out, " ")
}

// has gives an agent a turn in this state on the first account.
func (d *desk) has(a team.Subject, state string) {
	d.t.Helper()
	check(d.t, d.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT OR REPLACE INTO turns(run,agent,session,provider,account,model,reasoning,persistent,state) VALUES(?,?,'s','scripted',?,'m','',0,?)`, "r-"+a.Agent, a.Agent, d.one, state)
		return err
	}))
}

func (d *desk) inputs() int { return d.received(d.member) }

func (d *desk) received(who team.Subject) int {
	d.t.Helper()
	var list []loop.Received
	check(d.t, d.DB.Read(d.t.Context(), func(tx *store.Tx) (err error) {
		list, err = d.Loop.Inputs(tx, who.Agent, 0, 100)
		return err
	}))
	return len(list)
}

// run starts the agents.
func (d *desk) run() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = d.Loop.Run(ctx, silent{}) }()
	d.t.Cleanup(func() { cancel(); d.Accounts.Close(); <-done })
}

func (d *desk) turn() *scripted.Turn {
	d.t.Helper()
	select {
	case x := <-d.turns:
		return x
	case <-time.After(10 * time.Second):
		d.t.Fatal("no turn")
		return nil
	}
}

func (d *desk) await(a team.Subject, ok func(loop.Status) bool) {
	d.t.Helper()
	var st loop.Status
	for range 5000 {
		check(d.t, d.DB.Read(d.t.Context(), func(tx *store.Tx) error {
			all, err := d.Loop.Status(tx, []id.Agent{a.Agent})
			st = all[a.Agent]
			return err
		}))
		if ok(st) {
			return
		}
		time.Sleep(time.Millisecond)
	}
	d.t.Fatalf("%+v", st)
}

func TestChatChangeOnSend(t *testing.T) {
	d := newDesk(t)
	start := accounts.Choice{Account: d.one, Model: scripted.Model}
	same := accounts.Choice{Account: d.one, Model: "both"}
	switched := accounts.Choice{Account: d.two, Model: "both"}
	refused := func(what string, c Change, target error) {
		t.Helper()
		before := d.models()
		_, err := d.owner(what, &c)
		want(t, err, target)
		if d.models() != before {
			t.Fatal(what, d.models())
		}
	}
	refused("stale", Change{same, switched}, team.ErrChanged)
	refused("no grant", Change{start, accounts.Choice{Account: d.one, Model: "other"}}, problem.Denied)
	refused("not offered", Change{start, accounts.Choice{Account: d.two, Model: "old"}}, problem.Denied)
	d.new.check = func() error { return errors.New("private text of the provider") }
	refused("provider down", Change{start, switched}, problem.Unavailable)
	short, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	d.new.check = func() error { <-short.Done(); return errors.New("private text of the provider") }
	_, err := d.SendOwner(short, OwnerMessage{Project: d.member.Project, To: d.member.Member, Key: "slow", Content: "x", Change: &Change{start, switched}})
	want(t, err, context.DeadlineExceeded)
	if d.inputs() != 0 {
		t.Fatal("sent after the time was over")
	}
	d.new.check = func() error { return nil }

	first, err := d.owner("k", &Change{start, same})
	check(t, err)
	if d.models() != "one both both old" || d.inputs() != 1 {
		t.Fatal("subagents keep their choice with the same account", d.models())
	}
	// A retry finds the first message, although the choice is another one now.
	again, err := d.owner("k", &Change{start, same})
	check(t, err)
	if !reflect.DeepEqual(first, again) || d.inputs() != 1 {
		t.Fatal(again)
	}
	_, err = d.owner("k", &Change{start, switched})
	want(t, err, problem.Conflict)
	if errors.Is(err, team.ErrChanged) {
		t.Fatal("a reused key is not a stale choice")
	}
	_, err = d.owner("l", &Change{same, switched})
	check(t, err)
	if d.models() != "two both both both" {
		t.Fatal(d.models())
	}
	// Both or nothing: the message is refused, so the choice stays.
	_, err = d.SendOwner(t.Context(), OwnerMessage{Project: d.member.Project, To: d.member.Member, Key: "m", Content: " ", Change: &Change{switched, start}})
	want(t, err, problem.Invalid)
	_, err = d.SendOwner(t.Context(), OwnerMessage{Project: d.member.Project, To: d.member.Member, Key: "n", Content: "x",
		Attachments: []id.Attachment{"att-gone"}, Change: &Change{switched, start}})
	want(t, err, problem.Invalid)
	if d.models() != "two both both both" || d.inputs() != 2 {
		t.Fatal(d.models(), d.inputs())
	}
}

// Only the old account can tell how an uncertain turn ended, so the choice stays, and
// the message with it. Nothing of it is used up: the same request works later.
func TestChangeWhileUncertain(t *testing.T) {
	d := newDesk(t)
	start := accounts.Choice{Account: d.one, Model: scripted.Model}
	switched := accounts.Choice{Account: d.two, Model: "both"}
	a, err := d.Messages.Upload(t.Context(), d.member.Project, "note", strings.NewReader("text"))
	check(t, err)
	msg := OwnerMessage{Project: d.member.Project, To: d.member.Member, Key: "k", Content: "Go on", Attachments: []id.Attachment{a.ID}, Change: &Change{start, switched}}
	for _, who := range []team.Subject{d.member, d.b} {
		d.has(who, "uncertain")
		_, err = d.SendOwner(t.Context(), msg)
		want(t, err, problem.Busy)
		if d.models() != "one scripted both old" || d.inputs() != 0 {
			t.Fatal(d.models(), d.inputs())
		}
		if who == d.b {
			d.has(who, "rolled_back")
		}
	}
	// Without a change, the message is stored and waits.
	_, err = d.owner("plain", nil)
	check(t, err)
	d.has(d.member, "rolled_back")
	first, err := d.SendOwner(t.Context(), msg)
	check(t, err)
	if d.models() != "two both both both" || d.inputs() != 2 || len(first.Attachments) != 1 {
		t.Fatal(d.models(), d.inputs(), first)
	}
	d.has(d.member, "uncertain")
	again, err := d.SendOwner(t.Context(), msg)
	check(t, err)
	if again.ID != first.ID || d.inputs() != 2 {
		t.Fatal(again)
	}
}

// The key belongs to the request as it was, also if its uploads cannot be used.
func TestKeyOfOtherRequest(t *testing.T) {
	d := newDesk(t)
	_, err := d.owner("k", nil)
	check(t, err)
	for _, n := range []int{1, 257} {
		_, err := d.SendOwner(t.Context(), OwnerMessage{Project: d.member.Project, To: d.member.Member, Key: "k", Content: "Go on", Attachments: make([]id.Attachment, n)})
		want(t, err, problem.Conflict)
	}
	if d.inputs() != 1 {
		t.Fatal(d.inputs())
	}
}

// The grants change while the provider is asked. The choice must be checked again.
func TestGrantsChangeDuringSend(t *testing.T) {
	d := newDesk(t)
	start := accounts.Choice{Account: d.one, Model: scripted.Model}
	left := 1
	d.old.check = func() error {
		if left--; left < 0 {
			return nil
		}
		return d.write(func(tx *store.Tx) error {
			return d.Team.SetGrants(tx, d.member.Project, accounts.Grants{d.one: {scripted.Model: {}}})
		})
	}
	_, err := d.owner("k", &Change{start, accounts.Choice{Account: d.one, Model: "both"}})
	want(t, err, problem.Denied)
	if d.inputs() != 0 {
		t.Fatal("the message was sent")
	}
}

// A message with another account is answered there, by an agent that knows the
// conversation so far.
func TestChangeContinuesConversation(t *testing.T) {
	d := newDesk(t)
	d.run()
	_, err := d.owner("a", nil)
	check(t, err)
	d.turn().Finish("done")
	d.await(d.member, func(st loop.Status) bool { return st.Run == "" && st.Inputs == 0 && st.Activity == loop.Idle })
	next := accounts.Choice{Account: d.two, Model: scripted.Model}
	m, err := d.owner("b", &Change{accounts.Choice{Account: d.one, Model: scripted.Model}, next})
	check(t, err)
	x := d.turn()
	if x.Request.Handoff == nil || !strings.Contains(x.Request.Handoff.Preview(), "done") {
		t.Fatal("the other account does not know the conversation")
	}
	x.Finish("done again")
	d.await(d.member, func(st loop.Status) bool { return st.Run == "" && st.Inputs == 0 && st.Activity == loop.Idle })
	check(t, d.DB.Read(t.Context(), func(tx *store.Tx) error {
		list, _, err := messages.Before(tx, d.member.Member, 0)
		if len(list) != 2 || list[1].ID != m.ID {
			t.Fatal(list)
		}
		return err
	}))
}

// A limit belongs to the choice that reached it. The member continues with another
// one at once, and its subagents once somebody asks them to.
func TestChangeEndsLimit(t *testing.T) {
	d := newDesk(t)
	d.old.limit = &provider.LimitError{Kind: provider.UsageLimit, ResetsAt: time.Now().Add(time.Hour)}
	check(t, d.write(func(tx *store.Tx) error {
		before, _, err := team.Selections(tx, d.member.Member)
		if err != nil {
			return err
		}
		next := slices.Clone(before)
		for i := range next {
			next[i].Choice.Model = scripted.Model
		}
		return d.Team.SetSelections(tx, d.member.Member, before, next)
	}))
	d.run()
	_, err := d.owner("a", nil)
	check(t, err)
	check(t, d.write(func(tx *store.Tx) error {
		return d.Loop.Enqueue(tx, d.a.Agent, loop.Input{Key: "work", Kind: loop.KindMessage, Delivery: team.Direct, Text: "Work", From: "parent", Ref: "m1"})
	}))
	limited := func(inputs int) func(loop.Status) bool {
		return func(st loop.Status) bool {
			return st.Problem == loop.LimitReached && st.Run == "" && st.Inputs == inputs
		}
	}
	d.await(d.member, limited(1))
	d.await(d.a, limited(1))
	_, err = d.owner("b", nil)
	check(t, err)
	d.await(d.member, limited(2))

	// The subagent keeps its choice, and so its limit.
	start := accounts.Choice{Account: d.one, Model: scripted.Model}
	same := accounts.Choice{Account: d.one, Model: scripted.Model, Reasoning: provider.ReasoningHigh}
	_, err = d.owner("c", &Change{start, same})
	check(t, err)
	d.await(d.member, limited(3))
	d.await(d.a, limited(1))

	_, err = d.owner("d", &Change{same, accounts.Choice{Account: d.two, Model: scripted.Model}})
	check(t, err)
	x := d.turn()
	if n := strings.Count(x.Request.Input, "Go on"); n != 4 {
		t.Fatal(n, x.Request.Input)
	}
	x.Finish("done")
	d.await(d.member, func(st loop.Status) bool { return st.Activity == loop.Idle && st.Problem == "" && st.Inputs == 0 })
	d.await(d.a, func(st loop.Status) bool { return st.Waiting == loop.Ready && st.Inputs == 1 })
}

type silent struct{}

func (silent) Definitions(team.Subject) []provider.Tool { return nil }
func (silent) Call(context.Context, loop.Attempt, provider.ToolCall, <-chan struct{}) (provider.ToolResult, error) {
	return provider.ToolResult{}, nil
}
func (silent) SaveTranscript(_ context.Context, _ team.Subject, write func(io.Writer) error) error {
	return write(io.Discard)
}
func (silent) Evidence(context.Context, loop.Attempt, provider.ToolCall) (loop.Evidence, error) {
	return "", nil
}

// A direct message reopens a member, but no subagent. A retry reopens nothing.
func TestReopen(t *testing.T) {
	d := newDesk(t)
	archive := func(a team.Subject) {
		check(t, d.write(func(tx *store.Tx) error { return d.Team.SetArchived(tx, a.Agent, true) }))
	}
	archived := func(a team.Subject) (yes bool) {
		check(t, d.DB.Read(t.Context(), func(tx *store.Tx) error {
			who, err := team.Find(tx, a.Agent)
			yes = who.Archived
			return err
		}))
		return yes
	}
	archive(d.a)
	archive(d.member)
	_, err := d.SendOwner(t.Context(), OwnerMessage{Project: d.member.Project, To: d.member.Member, Key: "x", Content: ""})
	want(t, err, problem.Invalid)
	if !archived(d.member) {
		t.Fatal("a refused message has reopened the member")
	}
	_, err = d.owner("k", nil)
	check(t, err)
	if archived(d.member) || !archived(d.a) || archived(d.b) {
		t.Fatal("wrong agents reopened")
	}
	err = d.write(func(tx *store.Tx) error {
		who, err := team.Find(tx, d.member.Agent)
		if err != nil {
			return err
		}
		_, err = d.Deliver(tx, messages.Draft{From: who, To: "a", Content: "x", Key: "k"})
		return err
	})
	want(t, err, problem.Conflict)
	archive(d.member)
	_, err = d.owner("k", nil)
	check(t, err)
	if !archived(d.member) {
		t.Fatal("a retry has reopened the member")
	}
}

// While the files of a message are read, its recipient gets another name and a new
// subagent gets the old one. Neither may receive the message.
func TestRecipientChangesDuringCapture(t *testing.T) {
	d := newDesk(t)
	send := func(key, to string) (messages.Message, error) {
		return d.SendAgent(t.Context(), func(tx *store.Tx) (team.Subject, error) { return team.Find(tx, d.member.Agent) },
			messages.Draft{To: to, Content: "Files", Key: key, Attachments: []string{"~/note"}})
	}
	_, err := send("nobody", "nobody")
	want(t, err, problem.NotFound)
	if d.disk.reads != 0 {
		t.Fatal("read files for nobody")
	}
	first, err := send("before", "a")
	check(t, err)

	var next team.Subject
	d.disk.read = func() {
		check(t, d.write(func(tx *store.Tx) (err error) {
			if _, err = tx.Exec(`UPDATE agents SET name='c' WHERE id=?`, d.a.Agent); err != nil {
				return err
			}
			next, err = d.Team.CreateSubagent(tx, d.member, team.NewSubagent{Name: "a"})
			return err
		}))
	}
	_, err = send("during", "a")
	want(t, err, problem.Conflict)
	d.disk.read = nil
	if d.received(d.a) != 1 || d.received(next) != 0 {
		t.Fatal("somebody got the message")
	}
	check(t, d.DB.Read(t.Context(), func(tx *store.Tx) error {
		var messages, deliveries, files int
		err := tx.QueryRow(`SELECT (SELECT count(*) FROM messages), (SELECT count(*) FROM deliveries), (SELECT count(*) FROM attachments)`).Scan(&messages, &deliveries, &files)
		if messages != 1 || deliveries != 1 || files != 1 {
			t.Fatal(messages, deliveries, files)
		}
		return err
	}))

	// A retry of the first message by the ID reads and wakes nothing. By the name it
	// would now go to somebody else.
	reads := d.disk.reads
	again, err := send("before", string(d.a.Agent))
	check(t, err)
	_, err = send("before", "a")
	want(t, err, problem.Conflict)
	if again.ID != first.ID || d.disk.reads != reads || d.received(d.a) != 1 || d.received(next) != 0 {
		t.Fatal(again, d.disk.reads)
	}
}
