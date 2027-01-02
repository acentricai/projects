package loop

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
)

// world is a Core with one account for its agents and a second one to move them to.
// The provider survives a crash, as the files of a real one do. Everything in process
// belongs to the running Core.
type world struct {
	sentAt  atomic.Int64 // When an agent last sent the person a message.
	command sync.Map     // By agent, when its background command began that is still running.

	t      *testing.T
	dir    string
	model  *scripted.Provider
	other  *scripted.Provider
	turns  chan *scripted.Turn // Unless the test plays the model itself.
	probes chan probe          // Questions about the limits of an account.
	tools  Tools
	setup  func(*process)

	account  id.Account
	second   id.Account
	first    string // The profile of the first account.
	home     string // Of the second one.
	runtimes map[string]accounts.Factory
	grants   accounts.Grants
	manager  team.Subject

	*process
}

// process is what a crash ends.
type process struct {
	db       *store.DB
	team     *team.Service
	loop     *Service
	accounts *accounts.Service
	kill     func() // Ends it at once: nothing it does afterwards has an effect.

	dead     atomic.Bool
	leftover atomic.Bool  // Something of an interrupted turn still runs.
	occupied atomic.Bool  // The account is in use, or is being replaced.
	refused  atomic.Int32 // So often it was.
	repairs  atomic.Int32
	probes   chan<- probe
	busy     atomic.Int32          // So many leases fail before anything is sent.
	failure  atomic.Pointer[error] // Of the next turn, before anything is sent.
	reason   atomic.Pointer[error] // Of the next turn that ends early.
	unsteady atomic.Pointer[provider.SteerReceipt]
	asked    atomic.Pointer[question]
}

// probe waits for the test to say what the limits are, or until nobody wants to
// know it any more.
type probe struct {
	account id.Account
	model   string
	gone    <-chan struct{}
	limits  chan<- accounts.Limits
	err     chan<- error
}

// question holds the next answer about the status of a session.
type question struct{ asked, answer chan struct{} }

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

// newWorld opens a Core that does not run agents yet. A nil play sends the turns
// to the test.
func newWorld(t *testing.T, play func(*scripted.Turn)) *world {
	t.Helper()
	w := &world{t: t, dir: storetest.Dir(t), turns: make(chan *scripted.Turn, 100), probes: make(chan probe, 100), tools: newGates()}
	if play == nil {
		play = func(x *scripted.Turn) { w.turns <- x }
	}
	w.model, w.other = scripted.New(play), scripted.New(play)
	w.first, w.home = storetest.Dir(t), storetest.Dir(t)
	w.runtimes = map[string]accounts.Factory{"scripted": w.runtime, "antigravity": w.antigravity}
	w.open()
	w.grants = accounts.Grants{w.account: {scripted.Model: {}}, w.second: {scripted.Model: {}}}
	w.write(func(tx *store.Tx) (err error) {
		w.manager, err = w.team.CreateProject(tx, team.NewProject{Name: "Test", Grants: w.grants,
			Manager: team.NewMember{Machine: id.New[id.Machine](), Choice: w.choice()}})
		return err
	})
	w.pause(w.manager) // Or it would hear of each member that stops, and have a turn.
	return w
}

func (w *world) choice() accounts.Choice {
	return accounts.Choice{Account: w.account, Model: scripted.Model}
}

func (w *world) runtime(ctx context.Context, p provider.Profile) (provider.Provider, error) {
	if p.Home == w.home {
		return w.other.Open(ctx, p)
	}
	return w.model.Open(ctx, p)
}

// open builds the modules as Core does when it starts.
func (w *world) open() {
	w.t.Helper()
	db, err := store.Open(w.t.Context(), w.dir, events.Schema, accounts.Schema, places.Schema, team.Schema, Schema)
	check(w.t, err)
	log := events.New()
	p := &process{db: db, probes: w.probes, team: team.New(log), accounts: accounts.New(db, log, w.runtimes)}
	p.loop, err = New(w.t.Context(), db, log, p)
	check(w.t, err)
	p.loop.ToldHuman = func(*store.Tx, team.Subject) (time.Time, error) { return time.UnixMilli(w.sentAt.Load()), nil }
	p.loop.Background = func(_ *store.Tx, a id.Agent) (at time.Time, _ error) {
		if v, ok := w.command.Load(a); ok {
			at = v.(time.Time)
		}
		return at, nil
	}
	a, err := p.accounts.Register(w.t.Context(), "scripted", "Test", w.first)
	check(w.t, err)
	b, err := p.accounts.Register(w.t.Context(), "scripted", "Second", w.home)
	check(w.t, err)
	w.account, w.second = a.ID, b.ID
	p.kill = func() { p.dead.Store(true); db.Close(); p.accounts.Close() }
	w.process = p
	w.t.Cleanup(func() { p.kill() })
}

func (w *world) antigravity(ctx context.Context, profile provider.Profile) (provider.Provider, error) {
	p, err := w.model.Open(ctx, profile)
	return disguised{p, "antigravity"}, err
}

// disguised is a model under the name of another provider.
type disguised struct {
	provider.Provider
	name string
}

func (d disguised) Account(ctx context.Context) (provider.Account, error) {
	a, err := d.Provider.Account(ctx)
	a.Provider = d.name
	return a, err
}

func (d disguised) Models(ctx context.Context) (provider.Catalog, error) {
	all, err := d.Provider.Models(ctx)
	for i := range all {
		all[i].Provider = d.name
	}
	return all, err
}

// start runs the agents until the process is killed or the test ends.
func (w *world) start() {
	p := w.process
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := p.loop.Run(ctx, mortal{w.tools, p}); err != nil {
			w.t.Error(err)
		}
	}()
	p.kill = func() {
		p.dead.Store(true)
		p.db.Close()
		cancel()
		p.accounts.Close()
		<-done
	}
}

// restart is what happens after a crash.
func (w *world) restart() {
	w.kill()
	w.open()
	w.start()
}

var errDead = errors.New("this process has crashed")

// crashed holds a call of a dead process until its database is closed. Otherwise
// the process could still save errDead, which no crash can cause.
func (p *process) crashed() bool {
	if !p.dead.Load() {
		return false
	}
	<-p.closed()
	return true
}

func (p *process) WithSelection(ctx context.Context, o accounts.Owner, c accounts.Choice, g accounts.Grants, use func(context.Context, accounts.Sessions) error) error {
	if p.busy.Add(-1) >= 0 {
		return provider.ErrCapacityExceeded
	}
	if p.occupied.Load() {
		p.refused.Add(1)
		return accounts.ErrBusy
	}
	return p.accounts.WithSelection(ctx, o, c, g, func(ctx context.Context, s accounts.Sessions) error { return use(ctx, lent{s, p}) })
}

func (p *process) WithRecovery(ctx context.Context, account id.Account, session string, use func(context.Context, accounts.Repair) error) error {
	p.repairs.Add(1)
	if p.occupied.Load() {
		p.refused.Add(1)
		return accounts.ErrBusy
	}
	return p.accounts.WithRecovery(ctx, account, session, func(ctx context.Context, r accounts.Repair) error { return use(ctx, repairing{r, p}) })
}

func (p *process) WithEnded(ctx context.Context, account id.Account, session string, use func(context.Context) error) error {
	if p.leftover.Load() {
		return accounts.ErrBusy
	}
	return p.accounts.WithEnded(ctx, account, session, use)
}

func (p *process) PreviewLimits(ctx context.Context, account id.Account, _ accounts.Grants, model string) (accounts.Limits, error) {
	if p.occupied.Load() {
		p.refused.Add(1)
		return accounts.Limits{}, accounts.ErrBusy
	}
	limits, failed := make(chan accounts.Limits), make(chan error)
	p.probes <- probe{account, model, ctx.Done(), limits, failed}
	select {
	case l := <-limits:
		return l, nil
	case err := <-failed:
		return accounts.Limits{}, err
	case <-ctx.Done():
		return accounts.Limits{}, ctx.Err()
	}
}

type lent struct {
	accounts.Sessions
	p *process
}

func (l lent) Create(ctx context.Context, c provider.SessionConfig) (provider.Session, error) {
	s, err := l.Sessions.Create(ctx, c)
	return conversation{s, l.p}, err
}

func (l lent) Open(ctx context.Context, session string) (provider.Session, error) {
	s, err := l.Sessions.Open(ctx, session)
	return conversation{s, l.p}, err
}

type conversation struct {
	provider.Session
	p *process
}

func (c conversation) Run(ctx context.Context, r provider.RunRequest, h provider.Handlers) (provider.Result, error) {
	if c.p.crashed() {
		return provider.Result{}, errDead
	}
	if err := c.p.failure.Swap(nil); err != nil {
		return provider.Result{}, *err
	}
	result, err := c.Session.Run(ctx, r, h)
	if err != nil {
		if reason := c.p.reason.Swap(nil); reason != nil {
			err = errors.Join(err, *reason)
		}
	}
	return result, err
}

func (c conversation) Status(ctx context.Context) (provider.SessionStatus, error) {
	if q := c.p.asked.Swap(nil); q != nil {
		close(q.asked)
		<-q.answer
	}
	return c.Session.Status(ctx)
}

func (c conversation) Steer(ctx context.Context, r provider.SteerRequest) (provider.SteerReceipt, error) {
	if c.p.crashed() {
		return provider.SteerReceipt{}, errDead
	}
	if x := c.p.unsteady.Swap(nil); x != nil {
		return provider.SteerReceipt{MessageID: r.MessageID, AttemptID: r.Run.AttemptID, State: x.State}, provider.ErrStaleRun
	}
	return c.Session.Steer(ctx, r)
}

func (c conversation) Rollback(ctx context.Context) error {
	return repairing{c.Session, c.p}.Rollback(ctx)
}

type repairing struct {
	accounts.Repair
	p *process
}

func (r repairing) Rollback(ctx context.Context) error {
	if r.p.crashed() {
		return errDead
	}
	return r.Repair.Rollback(ctx)
}

func (r repairing) Adopt(ctx context.Context, a provider.Adoption) (provider.Result, error) {
	if r.p.crashed() {
		return provider.Result{}, errDead
	}
	return r.Repair.Adopt(ctx, a)
}

// mortal makes sure that a dead process calls no tools.
type mortal struct {
	Tools
	p *process
}

func (m mortal) Call(ctx context.Context, at Attempt, c provider.ToolCall, release <-chan struct{}) (provider.ToolResult, error) {
	if m.p.crashed() {
		return provider.ToolResult{}, errDead
	}
	return m.Tools.Call(ctx, at, c, release)
}

// gates is a tool that the test lets return.
type gates chan gate

type gate struct {
	at      Attempt
	call    provider.ToolCall
	release <-chan struct{}
	done    chan struct{}
}

func newGates() gates { return make(gates, 100) }

func (g gates) Definitions(team.Subject) []provider.Tool {
	return []provider.Tool{{Name: "test", InputSchema: json.RawMessage(`{"type":"object"}`)}}
}

func (g gates) Call(ctx context.Context, at Attempt, c provider.ToolCall, release <-chan struct{}) (provider.ToolResult, error) {
	x := gate{at, c, release, make(chan struct{})}
	g <- x
	select {
	case <-ctx.Done():
		return provider.ToolResult{}, ctx.Err()
	case <-release:
		return provider.ToolResult{Text: "released"}, nil
	case <-x.done:
		return provider.ToolResult{Text: "completed"}, nil
	}
}

func (g gates) SaveTranscript(_ context.Context, _ team.Subject, write func(io.Writer) error) error {
	return write(io.Discard)
}

func (g gates) Evidence(context.Context, Attempt, provider.ToolCall) (Evidence, error) {
	return "", nil
}

func (w *world) write(fn func(*store.Tx) error) {
	w.t.Helper()
	check(w.t, w.db.Write(w.t.Context(), fn))
}

func (w *world) read(fn func(*store.Tx) error) {
	w.t.Helper()
	check(w.t, w.db.Read(w.t.Context(), fn))
}

func (w *world) member() (m team.Subject) {
	w.t.Helper()
	w.write(func(tx *store.Tx) (err error) {
		m, err = w.team.CreateMember(tx, w.manager, team.NewMember{Name: "Member", Machine: id.New[id.Machine](), Choice: w.choice()})
		return err
	})
	return m
}

// message is an input that the model sees as one readable line.
func message(key string, d team.Delivery) Input {
	return Input{Key: key, Kind: KindSystem, Delivery: d, Text: "input " + key, At: time.Unix(1, 0)}
}

func (w *world) send(a team.Subject, key string, d team.Delivery) {
	w.t.Helper()
	w.write(func(tx *store.Tx) error { return w.loop.Enqueue(tx, a.Agent, message(key, d)) })
}

func (w *world) pause(a team.Subject) {
	w.t.Helper()
	w.write(func(tx *store.Tx) error { return w.loop.Pause(tx, a.Agent) })
}

func (w *world) resume(a team.Subject) {
	w.t.Helper()
	w.write(func(tx *store.Tx) error { return w.loop.Resume(tx, a.Agent) })
}

func (w *world) status(a team.Subject) (st Status) {
	w.t.Helper()
	w.read(func(tx *store.Tx) error {
		all, err := w.loop.Status(tx, []id.Agent{a.Agent})
		st = all[a.Agent]
		return err
	})
	return st
}

// wait returns the status once it satisfies the condition.
func (w *world) wait(a team.Subject, what string, ok func(Status) bool) Status {
	w.t.Helper()
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(time.Millisecond) {
		st := w.status(a)
		if ok(st) {
			return st
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("the agent is not %s: %+v", what, st)
		}
	}
}

// settled waits until an agent has nothing to do.
func (w *world) settled(a team.Subject) {
	w.t.Helper()
	w.wait(a, "settled", func(st Status) bool {
		return st.Activity == Idle && st.Problem == "" && st.Waiting == "" && st.Inputs == 0
	})
}

func (w *world) stopped(a team.Subject, p Problem) {
	w.t.Helper()
	w.wait(a, "stopped with "+string(p), func(st Status) bool { return st.Phase == "" && st.Problem == p })
}

func (w *world) transcript(a team.Subject) (all []Entry) {
	w.t.Helper()
	w.read(func(tx *store.Tx) (err error) {
		all, err = w.loop.Transcript(tx, a.Agent, Window{}, 1000)
		return err
	})
	return all
}

func (w *world) inputs(a team.Subject) (all []Received) {
	w.t.Helper()
	w.read(func(tx *store.Tx) (err error) { all, err = w.loop.Inputs(tx, a.Agent, 0, 1000); return err })
	return all
}

func states(all []Received) (out []State) {
	for _, in := range all {
		out = append(out, in.State)
	}
	return out
}

// begin stores a turn with everything that waits, without a provider.
func (w *world) begin(a team.Subject, run id.Run) (turn, batch, error) {
	w.t.Helper()
	return w.beginIn("session", a, run)
}

// beginIn is for several agents, because each session belongs to one.
func (w *world) beginIn(session string, a team.Subject, run id.Run) (t turn, b batch, err error) {
	w.t.Helper()
	t = turn{Subject: a, run: run, session: session, choice: w.choice()}
	err = w.db.Write(w.t.Context(), func(tx *store.Tx) error {
		_, _, revision, err := team.Assignment(tx, a.Agent)
		if err != nil {
			return err
		}
		if b, err = load(tx, a.Agent, true); err != nil {
			return err
		}
		return w.loop.begin(tx, admission{revision: revision}, t, b)
	})
	return t, b, err
}

func (w *world) steer(t turn, attempt string) (b batch, err error) {
	w.t.Helper()
	err = w.db.Write(w.t.Context(), func(tx *store.Tx) error {
		if b, err = load(tx, t.Agent, false); err != nil {
			return err
		}
		if b.empty() {
			return errChanged
		}
		return bindSteer(tx, t, w.choice(), provider.RunRef{SessionID: t.session, RunID: string(t.run), AttemptID: attempt}, b)
	})
	return b, err
}

func (w *world) record(t turn, sequence uint64, item provider.Item, steered batch) error {
	return w.db.Write(w.t.Context(), func(tx *store.Tx) error {
		return record(tx, t.Agent, provider.Event{RunID: string(t.run), Sequence: sequence, Item: item}, steered)
	})
}

func (w *world) commit(t turn, c provider.RunCheckpoint) error {
	c.RunID = string(t.run)
	return w.db.Write(w.t.Context(), func(tx *store.Tx) error { return w.loop.commit(tx, t, c) })
}

func (w *world) rollback(t turn) {
	w.t.Helper()
	w.write(func(tx *store.Tx) error {
		return errors.Join(w.loop.uncertain(tx, t), w.loop.rollback(tx, t, nil))
	})
}

func equal[T comparable](t *testing.T, what string, got []T, want ...T) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}

func TestStatusBatch(t *testing.T) {
	w := newWorld(t, nil)
	first := w.member()
	other := w.member()
	archived := w.member()
	w.write(func(tx *store.Tx) error {
		return errors.Join(
			w.loop.Pause(tx, other.Agent),
			w.team.SetArchived(tx, archived.Agent, true),
		)
	})
	w.read(func(tx *store.Tx) error {
		empty, err := w.loop.Status(tx, nil)
		if err != nil || len(empty) != 0 {
			t.Fatalf("empty Status: %v %v", empty, err)
		}
		got, err := w.loop.Status(tx, []id.Agent{first.Agent, other.Agent, archived.Agent, "ag-missing", first.Agent})
		if err != nil {
			return err
		}
		if len(got) != 3 {
			t.Fatalf("got %d entries, want 3: %+v", len(got), got)
		}
		if got[first.Agent].Activity != Idle || got[other.Agent].Activity != Paused || !got[other.Agent].Paused || got[archived.Agent].Activity != Archived {
			t.Fatalf("unexpected statuses: %+v", got)
		}
		if _, ok := got["ag-missing"]; ok {
			t.Fatal("missing agent included")
		}
		return nil
	})
}
