package tools

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/automations"
	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/commands/bash"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
	"github.com/acentricai/projects/internal/link"
)

// office is a Manager who has the member commands. Turns stay open until the test
// ends them.
type office struct {
	Members
	t       *testing.T
	manager team.Subject
	account string
	turns   chan *scripted.Turn
	loop    *loop.Service
}

// offline has no connected Host.
type offline struct{}

func (offline) Ready(id.Host) (int64, bool)           { return 0, false }
func (offline) Machine(id.Host) (link.Machine, error) { return nil, link.ErrOffline }

func newOffice(t *testing.T) *office {
	t.Helper()
	return officeAt(t, placestest.Config())
}

func officeAt(t *testing.T, registry *places.Registry) *office {
	t.Helper()
	db := storetest.Open(t, events.Schema, accounts.Schema, places.Schema, machines.Schema, commands.Schema, team.Schema, loop.Schema, messages.Schema, automations.Schema)
	log, o := events.New(), &office{t: t, turns: make(chan *scripted.Turn, 10)}
	ac := accounts.New(db, log, map[string]accounts.Factory{"scripted": scripted.New(func(x *scripted.Turn) { o.turns <- x }).Open})
	t.Cleanup(ac.Close)
	account, err := ac.Register(t.Context(), "scripted", "test", storetest.Dir(t))
	o.check(err)
	o.account = string(account.ID)
	o.loop, err = loop.New(t.Context(), db, log, ac)
	o.check(err)
	ms := machines.New(db, log, offline{}, registry)
	mail, err := messages.Open(t.Context(), db, log, o.loop, ms, storetest.Dir(t))
	o.check(err)
	o.Members = Members{Callers{DB: db, Machines: ms}, workflows.Members{Machines: ms,
		Mail: workflows.Mail{DB: db, Log: log, Accounts: ac, Team: team.New(log), Loop: o.loop, Messages: mail, Automations: automations.New(db, log, mail, nil, ms.Ready)}}}
	o.manager = o.project("One")
	return o
}

func (o *office) check(err error) {
	o.t.Helper()
	if err != nil {
		o.t.Fatal(err)
	}
}

func (o *office) write(sql string, args ...any) {
	o.t.Helper()
	o.check(o.DB.Write(o.t.Context(), func(tx *store.Tx) error { _, err := tx.Exec(sql, args...); return err }))
}

func (o *office) project(name string) (manager team.Subject) {
	o.t.Helper()
	o.check(o.DB.Write(o.t.Context(), func(tx *store.Tx) error {
		m, err := o.Machines.Attach(tx, id.New[id.Host]())
		if err != nil {
			return err
		}
		k := id.Account(o.account)
		manager, err = o.Work.Team.CreateProject(tx, team.NewProject{Name: name, Grants: accounts.Grants{k: {scripted.Model: {}}},
			Manager: team.NewMember{Machine: m, Choice: accounts.Choice{Account: k, Model: scripted.Model}}})
		return err
	}))
	return manager
}

type act func(context.Context, workflows.Who, Call) (any, error)

// call runs a command of the Manager and returns the fields of its receipt.
func (o *office) call(run act, want error, args ...string) (out struct {
	ID, Name, Account, Model, Reasoning string
	MachineState                        string `json:"machine_state"`
	Paused, Archived, Topic             *bool
}) {
	o.t.Helper()
	v, err := run(o.t.Context(), func(tx *store.Tx) (team.Subject, error) { return team.Find(tx, o.manager.Agent) }, Call{Args: args})
	if !errors.Is(err, want) {
		o.t.Fatalf("%q: %v, want %v", args, err, want)
	}
	if err == nil {
		o.decode(v, &out)
	}
	return out
}

func (o *office) decode(v, into any) {
	o.t.Helper()
	data, err := json.Marshal(v)
	o.check(err)
	o.check(json.Unmarshal(data, into))
}

func (o *office) add(name string, more ...string) string {
	o.t.Helper()
	return o.call(o.create, nil, append([]string{"--name", name, "--account", o.account, "--model", scripted.Model}, more...)...).ID
}

func (o *office) page(want error, args ...string) (names string, next string) {
	o.t.Helper()
	v, err := o.list(o.t.Context(), func(tx *store.Tx) (team.Subject, error) { return team.Find(tx, o.manager.Agent) }, Call{Args: args})
	if !errors.Is(err, want) {
		o.t.Fatalf("%q: %v, want %v", args, err, want)
	}
	page, _ := v.(memberPage)
	for _, m := range page.Members {
		if m.LastActive.IsZero() {
			o.t.Fatal("no last activity", m)
		}
		names += m.Name
	}
	return names, page.Next
}

func (o *office) details(member string) (d memberDetails) {
	o.t.Helper()
	v, err := o.get(o.t.Context(), func(tx *store.Tx) (team.Subject, error) { return team.Find(tx, o.manager.Agent) }, Call{Args: []string{member}})
	o.check(err)
	return v.(memberDetails)
}

func (o *office) agent(member string) (a id.Agent) {
	o.t.Helper()
	o.check(o.DB.Read(o.t.Context(), func(tx *store.Tx) error {
		s, err := team.Primary(tx, o.manager.Project, id.Member(member))
		a = s.Agent
		return err
	}))
	return a
}

func TestMemberCreateCLI(t *testing.T) {
	o := newOffice(t)
	base := []string{"--name", "Probe", "--account", o.account, "--model", scripted.Model}
	for _, args := range [][]string{
		nil, base[:2], base[:4], base[2:], append(base, "--machine-size", ""), append(base, "--machine-size", "bogus"), append(base, "--speed", "fast"),
		append(base, "--persistent"), append(base, "--message", ""), append(base, "extra"), append(base, "--idempotency-key", ""), append(base, "--reasoning", "bogus"),
		append(base, "--resource", ""), append(base, "--place", "bogus"), append(base, "--folder", ""),
	} {
		o.call(o.create, problem.Invalid, args...)
	}
	o.call(o.create, problem.Denied, "--name", "Denied", "--account", o.account, "--model", "other")
	if names, _ := o.page(nil); names != "" {
		t.Fatal("created", names)
	}
	args := append(base, "--machine-size", "xlarge", "--idempotency-key", "once")
	first := o.call(o.create, nil, args...)
	if !strings.HasPrefix(first.ID, "mb-") || first.Name != "Probe" || first.MachineState != "provisioning" {
		t.Fatal(first)
	}
	if again := o.call(o.create, nil, args...); again.ID != first.ID {
		t.Fatal("created it twice")
	}
	o.call(o.create, store.ErrConflict, append(base, "--machine-size", "large", "--idempotency-key", "once")...)
	if d := o.details(first.ID); d.Machine.Size != "xlarge" || d.Machine.State != "provisioning" || d.Machine.Host == "" || d.Reasoning != "high" || d.CreatedBy != team.Manager {
		t.Fatal(d)
	}
	if d := o.details(o.add("Low", "--reasoning", "low")); d.Machine.Size != "small" || d.Reasoning != "low" {
		t.Fatal(d)
	}

	n, _, err := parseNewMember(Call{Args: append(base, "--resource", "b", "--attach", "~/x", "--resource", "a", "--attach", "/y z"), Stdin: []byte("a brief")})
	if err != nil || n.Message != "a brief" || !slices.Equal(n.Resources, []string{"b", "a"}) || !slices.Equal(n.Attach, []string{"~/x", "/y z"}) {
		t.Fatal(n, err)
	}
	if n, _, err = parseNewMember(Call{Args: base, Stdin: []byte{}}); err != nil || n.Message != "" {
		t.Fatal("empty input is no message", n, err)
	}
	if _, _, err = parseNewMember(Call{Args: append(base, "--message", "x"), Stdin: []byte("y")}); !errors.Is(err, errUsage) {
		t.Fatal("two messages", err)
	}
}

// The Manager decides with an option whether the human works with a member directly.
func TestMemberTopicCLI(t *testing.T) {
	o := newOffice(t)
	is := func(member string, want bool) {
		t.Helper()
		v, err := o.list(t.Context(), func(tx *store.Tx) (team.Subject, error) { return team.Find(tx, o.manager.Agent) }, Call{})
		o.check(err)
		for _, m := range v.(memberPage).Members {
			if string(m.ID) == member && m.Topic != want {
				t.Fatal("in the list", m)
			}
		}
		if d := o.details(member); d.Topic != want {
			t.Fatal("alone", d)
		}
	}
	plain, design := o.add("Plain", "--message", "a brief"), o.add("Design", "--topic", "--message", "a brief", "--idempotency-key", "once")
	is(plain, false)
	is(design, true)
	if again := o.add("Design", "--topic", "--message", "a brief", "--idempotency-key", "once"); again != design {
		t.Fatal("created it twice")
	}
	for range 2 {
		if v := o.call(o.update, nil, plain, "--topic"); v.Topic == nil || !*v.Topic || v.Name != "" || v.Model != "" {
			t.Fatal(v)
		}
		is(plain, true)
	}
	if v := o.call(o.update, nil, design, "--topic=false", "--name", "Done"); v.Topic == nil || *v.Topic || v.Name != "Done" {
		t.Fatal(v)
	}
	is(design, false)
	o.call(o.update, problem.Invalid, plain, "--topic", "false") // Not what it looks like.
	o.call(o.update, problem.Invalid, plain, "--topic=maybe")
	is(plain, true)
	if v := o.call(o.update, nil, plain, "--name", "New"); v.Topic != nil {
		t.Fatal(v)
	}
	is(plain, true)
	o.call(o.control("archived", true, o.Work.Archive), nil, plain)
	if o.details(plain).Topic {
		t.Fatal("archived, but still a topic")
	}
	o.call(o.update, problem.Conflict, plain, "--topic", "--name", "Not")
	if d := o.details(plain); d.Name != "New" || d.Topic {
		t.Fatal("changed a part", d)
	}
}

// A request without the option is the one that an earlier release has stored.
func TestNewMemberWithoutTopic(t *testing.T) {
	if data, err := json.Marshal(workflows.NewMember{}); err != nil || strings.Contains(string(data), "Topic") || strings.Contains(string(data), "Place") || strings.Contains(string(data), "Folder") {
		t.Fatal(string(data), err)
	}
}

// A receipt has only what the command was about.
func TestMemberReceipts(t *testing.T) {
	o := newOffice(t)
	m := o.add("Probe")
	for _, args := range [][]string{nil, {m}, {m, "--name", ""}, {m, "--name", " "}, {m, "extra"}, {"--name", "x"}, {m, "--speed", "fast"}} {
		o.call(o.update, problem.Invalid, args...)
	}
	if v := o.call(o.update, nil, m, "--name", "New"); v.ID != m || v.Name != "New" || v.Model != "" || v.Paused != nil {
		t.Fatal(v)
	}
	if v := o.call(o.update, nil, m, "--reasoning", "low"); v.Name != "" || v.Account != o.account || v.Model != scripted.Model || v.Reasoning != "low" {
		t.Fatal(v)
	}
	pause, resume := o.control("paused", true, o.Work.Pause), o.control("paused", false, o.Work.Resume)
	archive, unarchive := o.control("archived", true, o.Work.Archive), o.control("archived", false, o.Work.Reopen)
	if v := o.call(pause, nil, m); v.ID != m || !*v.Paused || v.Archived != nil {
		t.Fatal(v)
	}
	for range 2 {
		if v := o.call(archive, nil, m); !*v.Archived || v.Paused != nil {
			t.Fatal(v)
		}
	}
	o.call(resume, problem.Conflict, m)
	for range 2 {
		if v := o.call(unarchive, nil, m); *v.Archived {
			t.Fatal(v)
		}
	}
	if d := o.details(m); !d.Paused || d.Archived || d.Name != "New" {
		t.Fatal("lost the pause", d)
	}
	if v := o.call(resume, nil, m); *v.Paused {
		t.Fatal(v)
	}
	// Only the members of this project, and not the Manager.
	mine := o.manager
	o.manager = o.project("Two")
	for _, target := range []string{m, string(o.manager.Member), string(mine.Member), "mb-unknown"} {
		for _, run := range []act{o.get, pause, resume, archive, unarchive, o.setupLogs, o.setupRetry} {
			o.call(run, problem.NotFound, target)
		}
		o.call(o.update, problem.NotFound, target, "--name", "x")
	}
}

func TestMemberPages(t *testing.T) {
	o := newOffice(t)
	if data, err := json.Marshal(memberPage{Members: []memberRow{}}); err != nil || string(data) != `{"members":[]}` {
		t.Fatal(string(data), err)
	}
	a, b, c := o.add("a"), o.add("b"), o.add("c")
	// All of them could have been created in the same millisecond.
	o.write(`UPDATE members SET created=1000`)
	order := []struct{ id, name string }{{a, "a"}, {b, "b"}, {c, "c"}}
	slices.SortFunc(order, func(x, y struct{ id, name string }) int { return strings.Compare(x.id, y.id) })
	var all string
	for _, m := range order {
		all += m.name
	}
	if names, next := o.page(nil, "--limit", "3"); names != all || next != "" {
		t.Fatal(names, next, "but want", all)
	}
	first, next := o.page(nil, "--limit", "1")
	if first != all[:1] || next == "" {
		t.Fatal(first, next)
	}
	o.call(o.control("archived", true, o.Work.Archive), nil, order[1].id)
	if names, next := o.page(nil, "--archived", "--limit", "1"); names != all[1:2] || next != "" {
		t.Fatal(names, next)
	}
	// What does not match is no reason for a cursor.
	o.call(o.control("paused", true, o.Work.Pause), nil, order[2].id)
	if names, next := o.page(nil, "--paused=false", "--limit", "1"); names != all[:1] || next != "" {
		t.Fatal(names, next)
	}
	// It stays valid when its member is gone.
	o.write(`DELETE FROM members WHERE id=?`, order[0].id)
	if names, next := o.page(nil, "--after", next, "--limit", "1"); names != all[2:] || next != "" {
		t.Fatal(names, next)
	}
	for _, args := range [][]string{{"--role", "member"}, {"--limit", "0"}, {"--limit", "1001"}, {"--after", "bad"}, {"--after", "1."}, {"--after", ""}, {"extra"}} {
		o.page(problem.Invalid, args...)
	}
}

// What agents, their subagents, commands and Machines do adds up to their member.
func TestMemberFacts(t *testing.T) {
	o := newOffice(t)
	m := o.add("a")
	o.add("b")
	var sub team.Subject
	o.check(o.DB.Write(t.Context(), func(tx *store.Tx) error {
		first, err := team.Find(tx, o.agent(m))
		if err != nil {
			return err
		}
		sub, err = o.Work.Team.CreateSubagent(tx, first, team.NewSubagent{Name: "audit"})
		if err != nil {
			return err
		}
		return o.loop.Enqueue(tx, sub.Agent, loop.Input{Key: "brief", Kind: loop.KindMessage, Delivery: team.Direct, From: "parent", Text: "private brief"})
	}))
	is := func(names string, args ...string) {
		t.Helper()
		if got, _ := o.page(nil, args...); got != names {
			t.Fatal(args, "found", got)
		}
	}
	is("ab", "--active=false")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = o.loop.Run(ctx, &Native{}) }()
	stop := func() { cancel(); <-done }
	defer stop()
	var turn *scripted.Turn
	select {
	case turn = <-o.turns:
	case <-time.After(10 * time.Second):
		t.Fatal("no turn")
	}
	var run id.Run
	o.check(o.DB.Read(t.Context(), func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT run FROM turns WHERE agent=?`, sub.Agent).Scan(&run)
	}))
	job := func(n int, kind, delivery, text string) {
		t.Helper()
		call, err := json.Marshal(provider.Event{RunID: string(run), Sequence: uint64(100 + n), Item: provider.ToolCall{ID: strconv.Itoa(n), Name: "bash", Arguments: []byte(`{"command":"` + text + `"}`)}})
		o.check(err)
		o.write(`INSERT INTO transcript(agent,run,sequence,at,event) VALUES(?,?,?,1,?)`, sub.Agent, run, 100+n, string(call))
		key := bash.CommandKey(bash.Scope{Run: run, Machine: sub.Machine, Agent: sub.Agent}, strconv.Itoa(n))
		o.write(`INSERT INTO commands(id,key,kind,machine,agent,number,submitted,snapshot,delivery) VALUES(?,?,?,'m',?,?,?,'{}',?)`, id.New[id.Command](), key, kind, sub.Agent, n, n, delivery)
	}
	job(1, "bash", "", strings.Repeat("ä", 300)) // The agent waits for this one.
	job(3, "automation", "", "private script")
	if d := o.details(m); !slices.Equal(d.Active, []string{"subagents"}) || !d.Subagents[0].Active || d.Subagents[0].Name != "audit" || d.Current != nil {
		t.Fatal(d)
	}
	job(2, "bash", "elapsed", "npm run dev")
	if c := o.details(m).Commands; len(c) != 2 || c[0].Command != strings.Repeat("ä", 240) || c[0].Background || c[1].Command != "npm run dev" || !c[1].Background || c[1].Agent != sub.Agent || !c[1].StartedAt.Equal(time.UnixMilli(2)) {
		t.Fatal(c)
	}
	o.call(o.control("paused", true, o.Work.Pause), nil, m)
	is("a", "--active", "--paused", "--error=false")
	if d := o.details(m); !slices.Equal(d.Active, []string{"subagents", "background_commands"}) || !d.Paused {
		t.Fatal(d)
	}
	turn.Finish("done")
	for end := time.Now().Add(10 * time.Second); o.details(m).Subagents[0].Active; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("still active")
		}
	}
	stop()

	// A failure of the Machine matters more than one of the member, and that more
	// than one of a subagent.
	fails := func(kind, text string) {
		t.Helper()
		is("a", "--error")
		d := o.details(m)
		if d.Error == nil || d.Error.Type != kind || !strings.Contains(d.Error.Message, text) {
			t.Fatal(d.Error)
		}
	}
	o.write(`INSERT INTO loops(agent,problem) VALUES(?,'failure') ON CONFLICT(agent) DO UPDATE SET problem=excluded.problem`, sub.Agent)
	fails("subagent_failed", "audit")
	if d := o.details(m); d.Subagents[0].Error != "failure" {
		t.Fatal(d.Subagents)
	}
	o.write(`INSERT INTO loops(agent,problem,refusal) VALUES(?,'authentication_required','on_hold') ON CONFLICT(agent) DO UPDATE SET problem=excluded.problem, refusal=excluded.refusal`, o.agent(m))
	fails("authentication_required", "on hold. Signing in again does not help")
	o.write(`UPDATE loops SET refusal='' WHERE agent=?`, o.agent(m))
	fails("authentication_required", "needs to sign in again")
	o.write(`UPDATE loops SET problem='model_unavailable' WHERE agent=?`, o.agent(m))
	fails("model_unavailable", "model")
	o.write(`UPDATE machines SET state='setting_up',problem='setup',setup_state='failed',exit_code=7 WHERE id=?`, o.details(m).Machine.ID)
	fails("machine_setup_failed", "code 7")
	if d := o.details(m); d.Machine.State != "failed" {
		t.Fatal(d.Machine)
	}
	o.write(`DELETE FROM machines WHERE id=?`, o.details(m).Machine.ID)
	d := o.details(m)
	if d.Error == nil || d.Error.Type != "machine_missing" {
		t.Fatal(d.Error)
	}
	data, err := json.Marshal(d)
	o.check(err)
	for _, private := range []string{"private", string(o.agent(m)), string(o.manager.Project)} {
		if strings.Contains(string(data), private) {
			t.Fatal("shows", private, string(data))
		}
	}
}

// The last activity is also what nobody else is told about.
func TestMemberLastActivity(t *testing.T) {
	o := newOffice(t)
	m := o.add("a")
	first := team.Subject{}
	o.check(o.DB.Read(t.Context(), func(tx *store.Tx) (err error) { first, err = team.Find(tx, o.agent(m)); return err }))
	journal := func() (n int) {
		t.Helper()
		o.check(o.DB.Read(t.Context(), func(tx *store.Tx) error { return tx.QueryRow(`SELECT count(*) FROM journal`).Scan(&n) }))
		return n
	}
	past := time.UnixMilli(1000).UTC()
	public := journal()
	var sub team.Subject
	do := func(fn func(*store.Tx) error) func() {
		return func() { t.Helper(); o.check(o.DB.Write(t.Context(), fn)) }
	}
	for _, x := range []struct {
		what string
		do   func()
	}{
		{"name", func() { o.call(o.update, nil, m, "--name", "b") }},
		{"choice", func() { o.call(o.update, nil, m, "--reasoning", "low") }},
		{"subagent", do(func(tx *store.Tx) (err error) {
			sub, err = o.Work.Team.CreateSubagent(tx, first, team.NewSubagent{Name: "audit"})
			return err
		})},
		{"input", do(func(tx *store.Tx) error {
			return o.loop.Enqueue(tx, sub.Agent, loop.Input{Key: "brief", Kind: loop.KindMessage, Delivery: team.Direct, From: "parent", Text: "brief"})
		})},
		{"input of a turn", func() {
			o.write(`INSERT INTO turns(run,agent,session,provider,account,model,reasoning,persistent,state) VALUES('r-1',?,'s','scripted','a','m','',0,'active')`, sub.Agent)
			o.write(`UPDATE inputs SET run='r-1',at=?`, time.Now().UnixMilli())
		}},
		{"transcript", func() {
			o.write(`UPDATE turns SET state='committed'`)
			o.write(`INSERT INTO transcript(agent,run,sequence,at,event) VALUES(?,'r-1',1,?,'{}')`, sub.Agent, time.Now().UnixMilli())
		}},
		{"message", func() {
			o.write(`INSERT INTO messages(number,id,project,member,sender,recipient,delivery,content,at,key,digest) VALUES(1,'msg-1',?,?,'manager','x','direct','Go',?,'k',x'')`, first.Project, m, time.Now().UnixMilli())
		}},
	} {
		o.write(`UPDATE members SET updated=?`, past.UnixMilli())
		o.write(`UPDATE messages SET at=?`, past.UnixMilli())
		o.write(`UPDATE inputs SET at=?`, past.UnixMilli())
		o.write(`UPDATE transcript SET at=?`, past.UnixMilli())
		if at := o.details(m).LastActive; !at.Equal(past) {
			t.Fatal("before", x.what, at)
		}
		x.do()
		if at := o.details(m).LastActive; time.Since(at) > time.Minute {
			t.Error(x.what, at)
		}
	}
	if got := journal(); got != public {
		t.Fatal("this was no test of private changes", public, got)
	}
}

// A wait that ends by itself is no error.
// The Manager continues without a turn of a member, or of one of its subagents.
func TestMemberAbandon(t *testing.T) {
	o := newOffice(t)
	m, other := o.add("a"), o.add("b")
	var sub team.Subject
	o.check(o.DB.Write(t.Context(), func(tx *store.Tx) error {
		first, err := team.Find(tx, o.agent(m))
		if err == nil {
			sub, err = o.Work.Team.CreateSubagent(tx, first, team.NewSubagent{Name: "audit"})
		}
		return err
	}))
	// Only so that the loop has its tools. It starts nothing.
	stopped, stop := context.WithCancel(t.Context())
	stop()
	o.check(o.loop.Run(stopped, &Native{}))
	for run, agent := range map[id.Run]id.Agent{"run-first": o.agent(m), "run-sub": sub.Agent} {
		o.write(`INSERT INTO turns(run,agent,session,provider,account,model,reasoning,persistent,state) VALUES(?,?,'s','scripted',?,'m','',0,'uncertain')`, run, agent, o.account)
		o.write(`INSERT INTO loops(agent,problem) VALUES(?,'reconciliation_required')`, agent)
		o.write(`INSERT INTO repairs(run,attempts) VALUES(?,5)`, run) // Core has tried.
	}
	stuck := func(first, second id.Run) {
		t.Helper()
		if d := o.details(m); d.Stuck != first || len(d.Subagents) != 1 || d.Subagents[0].Stuck != second {
			t.Fatal(d.Stuck, d.Subagents)
		}
	}
	stuck("run-first", "run-sub")
	o.call(o.abandon, problem.Invalid, m)
	o.call(o.abandon, problem.Invalid, m, "--turn", "run-sub", "more")
	o.call(o.abandon, problem.NotFound, m, "--turn", "other")
	o.call(o.abandon, problem.NotFound, other, "--turn", "run-sub")
	stuck("run-first", "run-sub")
	if out := o.call(o.abandon, nil, m, "--turn", "run-sub"); out.ID != m {
		t.Fatal(out)
	}
	stuck("run-first", "")
	o.call(o.abandon, nil, m, "--turn", "run-first")
	stuck("", "")
}

func TestMemberWaits(t *testing.T) {
	o := newOffice(t)
	m := o.add("a", "--message", "Go")
	due := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	wait := func(kind loop.Reason, due int64) {
		o.write(`INSERT OR REPLACE INTO waits(agent,reason,due,attempts,account,model,kind,window,reset) VALUES(?,?,?,1,'a','m','usage','',?)`, o.agent(m), kind, due, max(due, 0))
	}
	expect := func(why string, until time.Time) {
		t.Helper()
		d := o.details(m)
		if d.WaitingFor != why || !d.ResumeAt.Equal(until) || d.Error != nil || len(d.Active) != 0 {
			t.Fatal(d)
		}
		if names, _ := o.page(nil, "--error"); names != "" {
			t.Fatal(names)
		}
	}
	wait(loop.Failure, due.UnixMilli())
	expect("temporary_failure", due)
	wait(loop.Limit, -1)
	expect("manual_resume", time.Time{})
	wait(loop.Limit, due.UnixMilli())
	expect("provider_limit", due)
	o.call(o.control("paused", true, o.Work.Pause), nil, m)
	expect("", time.Time{})
}
