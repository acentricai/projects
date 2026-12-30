package accounts

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
)

// scriptedAccount returns an account whose turns arrive on the channel.
func scriptedAccount(t *testing.T) (*Service, *scripted.Provider, <-chan *scripted.Turn, Choice, Grants) {
	t.Helper()
	turns := make(chan *scripted.Turn, 10)
	p := scripted.New(func(x *scripted.Turn) { turns <- x })
	s, _ := newAccounts(t, p.Open)
	a := register(t, s, "scripted")
	return s, p, turns, Choice{Account: a, Model: scripted.Model}, Grants{a: {scripted.Model: {}}}
}

func agent(name id.Agent) Owner { return Owner{Project: "pr-1", Member: "mb-1", Agent: name} }

// run is what loop does with a turn: record it, run it, and settle it whatever
// happens to ctx.
func run(ctx context.Context, s *Service, o Owner, l Sessions, session provider.Session, sid string, name id.Run) error {
	op := Operation{Choice: l.Choice(), Session: sid, Run: name}
	if err := s.db.Write(ctx, func(tx *store.Tx) error { return BeginUsage(tx, o, op) }); err != nil {
		return err
	}
	_, runErr := session.Run(ctx, provider.RunRequest{RunID: string(name), Input: "hello"}, provider.Handlers{})
	ctx = context.WithoutCancel(ctx)
	st, err := session.Status(ctx)
	if err != nil {
		return err
	}
	return errors.Join(runErr, s.db.Write(ctx, func(tx *store.Tx) error {
		if c := st.LastCommitted; c != nil && c.RunID == string(name) {
			return FinishUsage(tx, op, c.Usage)
		}
		return nil // Uncertain until recovery.
	}))
}

func TestOneAgentIsCancelled(t *testing.T) {
	s, _, turns, c, g := scriptedAccount(t)
	lend := func(ctx context.Context, name id.Agent) <-chan error {
		done := make(chan error, 1)
		go func() {
			done <- s.WithSelection(ctx, agent(name), c, g, func(ctx context.Context, l Sessions) error {
				session, err := l.Create(ctx, provider.SessionConfig{ID: string(name)})
				if err != nil {
					return err
				}
				return run(ctx, s, agent(name), l, session, string(name), "run-"+id.Run(name))
			})
		}()
		return done
	}
	ctx, cancel := context.WithCancel(t.Context())
	first := lend(ctx, "ag-1")
	<-turns
	second := lend(t.Context(), "ag-2")
	other := <-turns
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	other.Usage = &provider.Usage{InputTokens: tokens(7)}
	other.Finish("done")
	check(t, <-second)
	if all, shares := usageOf(t, s, "mb-1"); all.Runs != 1 || all.Pending != 1 || *all.InputTokens != 7 || len(shares) != 2 {
		t.Fatal(all, shares)
	}
	// An interrupted turn stays pending until recovery settles it.
	check(t, s.WithSelection(t.Context(), agent("ag-1"), c, g, func(ctx context.Context, l Sessions) error {
		_, err := l.Open(ctx, "ag-1")
		return err
	}))
	if all, _ := usageOf(t, s, "mb-1"); all.Pending != 1 {
		t.Fatal("dropped the usage of a turn that may still be adopted", all)
	}
}

// Stopping Core waits for a turn that was cancelled but has not been settled.
func TestRetirementWaitsForSettlement(t *testing.T) {
	for _, how := range []string{"close", "failure"} {
		t.Run(how, func(t *testing.T) {
			s, p, turns, c, g := scriptedAccount(t)
			settling, finish := make(chan struct{}), make(chan struct{})
			done := make(chan error, 1)
			go func() {
				done <- s.WithSelection(t.Context(), agent("ag-1"), c, g, func(ctx context.Context, l Sessions) error {
					session, err := l.Create(ctx, provider.SessionConfig{ID: "s"})
					if err != nil {
						return err
					}
					_, err = session.Run(ctx, provider.RunRequest{RunID: "run-1", Input: "x"}, provider.Handlers{})
					close(settling)
					<-finish
					if _, e := session.Status(context.WithoutCancel(ctx)); e != nil || p.Stats().ShuttingDown {
						t.Error("the runtime closed before the turn was settled", e)
					}
					return err
				})
			}()
			turn := <-turns
			closed := make(chan struct{})
			if how == "close" {
				go func() { s.Close(); close(closed) }()
			} else {
				err := s.WithRecovery(t.Context(), c.Account, "s", func(context.Context, Repair) error { return provider.ErrRuntimeLost })
				if !errors.Is(err, provider.ErrRuntimeLost) {
					t.Fatal(err)
				}
				close(closed)
				if err := s.WithRecovery(t.Context(), c.Account, "s", nil); !errors.Is(err, ErrBusy) {
					t.Fatal("a failed runtime took new work", err)
				}
				turn.Lose(provider.NativeRunInterrupted, "")
			}
			<-settling
			close(finish)
			if err := <-done; !errors.Is(err, provider.ErrSessionLost) {
				t.Fatal(err)
			}
			<-closed
			if !p.Stats().ShuttingDown {
				t.Fatal("the runtime stayed open")
			}
		})
	}
}

// A completion whose reply was lost is adopted after the grant is gone.
func TestRecoveryWithoutGrant(t *testing.T) {
	s, _, turns, c, g := scriptedAccount(t)
	op := Operation{Choice: c, Session: "s", Run: "run-1"}
	go func() { (<-turns).Lose(provider.NativeRunCompleted, "answer") }()
	err := s.WithSelection(t.Context(), owner, c, g, func(ctx context.Context, l Sessions) error {
		session, err := l.Create(ctx, provider.SessionConfig{ID: "s"})
		check(t, err)
		return run(ctx, s, owner, l, session, "s", "run-1")
	})
	if !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal(err)
	}
	delete(g, c.Account)
	if err := s.WithSelection(t.Context(), owner, c, g, nil); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	check(t, s.WithRecovery(t.Context(), c.Account, "s", func(ctx context.Context, r Repair) error {
		if _, ok := r.(interface {
			Run(context.Context, provider.RunRequest, provider.Handlers) (provider.Result, error)
		}); ok {
			t.Error("recovery can run a model")
		}
		report, err := r.InspectRecovery(ctx)
		check(t, err)
		_, err = r.Adopt(ctx, provider.Adoption{RunID: report.RunID, EvidenceID: report.EvidenceID, FinalSequence: 1, Reconciled: true})
		check(t, err)
		st, err := r.Status(ctx)
		check(t, err)
		for range 2 { // The second time after a crash before the turn was stored.
			write(t, s, func(tx *store.Tx) error { return FinishUsage(tx, op, st.LastCommitted.Usage) })
		}
		return nil
	}))
	if all, _ := usageOf(t, s, "mb-1"); all.Runs != 1 || all.Pending != 0 || all.Missing.Input != 1 {
		t.Fatal(all)
	}
}

// Core stopped between the commit of the provider and its own.
func TestUsageReconciliation(t *testing.T) {
	s, _, turns, c, g := scriptedAccount(t)
	ctx := t.Context()
	op := func(run id.Run) Operation { return Operation{Choice: c, Session: "s", Run: run} }
	begin := func(run id.Run) {
		t.Helper()
		write(t, s, func(tx *store.Tx) error { return BeginUsage(tx, owner, op(run)) })
	}
	open := func(use func(provider.Session)) {
		t.Helper()
		check(t, s.WithSelection(ctx, owner, c, g, func(ctx context.Context, l Sessions) error {
			session, err := l.Open(ctx, "s")
			check(t, err)
			use(session)
			return nil
		}))
	}
	begin("run-1")
	go func() {
		x := <-turns
		x.Usage = &provider.Usage{InputTokens: tokens(42), CacheWriteTokens: tokens(9)}
		x.Finish("done")
	}()
	check(t, s.WithSelection(ctx, owner, c, g, func(ctx context.Context, l Sessions) error {
		session, err := l.Create(ctx, provider.SessionConfig{ID: "s"})
		check(t, err)
		_, err = session.Run(ctx, provider.RunRequest{RunID: "run-1", Input: "x"}, provider.Handlers{})
		return err
	}))
	for range 2 {
		open(func(provider.Session) {})
		if all, _ := usageOf(t, s, "mb-1"); all.Runs != 1 || all.Pending != 0 || *all.InputTokens != 42 || *all.CacheWriteTokens != 9 {
			t.Fatal("lost or repeated", all)
		}
	}
	// The next turn never reached the provider. The old commit is not its result.
	begin("run-2")
	open(func(provider.Session) {
		if all, _ := usageOf(t, s, "mb-1"); all.Runs != 1 || all.Pending != 0 {
			t.Fatal(all)
		}
		// While a lease has the session open, others leave its turn alone.
		begin("run-3")
		open(func(provider.Session) {})
		if all, _ := usageOf(t, s, "mb-1"); all.Pending != 1 {
			t.Fatal("settled the turn of another lease", all)
		}
	})
	write(t, s, func(tx *store.Tx) error { return DiscardUsage(tx, op("run-3")) })
	if err := s.WithSelection(ctx, agent("ag-2"), c, g, func(ctx context.Context, l Sessions) error {
		_, err := l.Open(ctx, "s")
		return err
	}); !errors.Is(err, errOwner) {
		t.Fatal("opened the session of another agent", err)
	}
}

func TestSessionsKeepTheChoice(t *testing.T) {
	s, _, _, c, g := scriptedAccount(t)
	settings := func(c Choice, use func(context.Context, Sessions) (provider.Session, error)) (x provider.Settings) {
		t.Helper()
		check(t, s.WithSelection(t.Context(), owner, c, g, func(ctx context.Context, l Sessions) error {
			if _, err := l.Create(ctx, provider.SessionConfig{ID: "x", Model: "other"}); !errors.Is(err, ErrDenied) {
				t.Error("created a session for a model that was not checked", err)
			}
			session, err := use(ctx, l)
			check(t, err)
			config, err := session.Config(ctx)
			x = config.Settings
			return err
		}))
		return x
	}
	open := func(ctx context.Context, l Sessions) (provider.Session, error) { return l.Open(ctx, "s") }
	c.Reasoning = provider.ReasoningHigh
	if x := settings(c, func(ctx context.Context, l Sessions) (provider.Session, error) {
		return l.Create(ctx, provider.SessionConfig{ID: "s", Settings: provider.Settings{Reasoning: provider.ReasoningLow}})
	}); x.Reasoning != provider.ReasoningHigh {
		t.Fatal(x)
	}
	for _, want := range []provider.Reasoning{provider.ReasoningLow, ""} {
		c.Reasoning = want
		if x := settings(c, open); x.Reasoning != want {
			t.Fatal(want, x)
		}
	}
}

// Rolling back the only turn leaves no usage, but the session keeps its owner.
func TestOwnerOutlivesRollback(t *testing.T) {
	s, _, turns, c, g := scriptedAccount(t)
	ctx := t.Context()
	go func() { (<-turns).Lose(provider.NativeRunInterrupted, "") }()
	err := s.WithSelection(ctx, owner, c, g, func(ctx context.Context, l Sessions) error {
		session, err := l.Create(ctx, provider.SessionConfig{ID: "s"})
		check(t, err)
		return run(ctx, s, owner, l, session, "s", "run-1")
	})
	if !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal(err)
	}
	check(t, s.WithRecovery(ctx, c.Account, "s", func(ctx context.Context, r Repair) error {
		check(t, r.Rollback(ctx))
		return s.db.Write(ctx, func(tx *store.Tx) error {
			return DiscardUsage(tx, Operation{Choice: c, Session: "s", Run: "run-1"})
		})
	}))
	if all, _ := usageOf(t, s, "mb-1"); all != (Totals{}) {
		t.Fatal("a rolled back turn left usage", all)
	}
	open := func(o Owner) error {
		return s.WithSelection(ctx, o, c, g, func(ctx context.Context, l Sessions) error {
			_, err := l.Open(ctx, "s")
			return err
		})
	}
	project := owner
	project.Project = "pr-2"
	for _, o := range []Owner{agent("ag-2"), project} {
		if err := open(o); !errors.Is(err, errOwner) {
			t.Error("opened the session of another owner", o, err)
		}
		if err := s.db.Write(ctx, func(tx *store.Tx) error {
			return BeginUsage(tx, o, Operation{Choice: c, Session: "s", Run: "run-2"})
		}); !errors.Is(err, errOwner) {
			t.Error("began a turn in the session of another owner", o, err)
		}
	}
	check(t, open(owner))
}

// slowStatus stops the first status that is read, after reading it.
type slowStatus struct {
	provider.Provider
	stopped       atomic.Bool
	read, release chan struct{}
}

func (p *slowStatus) OpenSession(ctx context.Context, id string) (provider.Session, error) {
	session, err := p.Provider.OpenSession(ctx, id)
	return slowSession{session, p}, err
}

type slowSession struct {
	provider.Session
	p *slowStatus
}

func (s slowSession) Status(ctx context.Context) (provider.SessionStatus, error) {
	st, err := s.Session.Status(ctx)
	if s.p.stopped.CompareAndSwap(false, true) {
		close(s.p.read)
		<-s.p.release
	}
	return st, err
}

// A lease that has read an idle session must not discard the turn that another
// lease begins before the first one has finished opening.
func TestOpenDuringReconciliation(t *testing.T) {
	slow := &slowStatus{read: make(chan struct{}), release: make(chan struct{})}
	p := scripted.New(nil)
	s, _ := newAccounts(t, func(ctx context.Context, x provider.Profile) (_ provider.Provider, err error) {
		slow.Provider, err = p.Open(ctx, x)
		return slow, err
	})
	a := register(t, s, "scripted")
	c, g := Choice{Account: a, Model: scripted.Model}, Grants{a: {scripted.Model: {}}}
	op := func(run id.Run) Operation { return Operation{Choice: c, Session: "s", Run: run} }
	check(t, s.WithSelection(t.Context(), owner, c, g, func(ctx context.Context, l Sessions) error {
		_, err := l.Create(ctx, provider.SessionConfig{ID: "s"})
		return err
	}))
	// Left behind by a stop of Core before the provider was asked.
	write(t, s, func(tx *store.Tx) error { return BeginUsage(tx, owner, op("run-1")) })

	lend := func(ctx context.Context, use func(context.Context) error) <-chan error {
		done := make(chan error, 1)
		go func() {
			done <- s.WithSelection(ctx, owner, c, g, func(ctx context.Context, l Sessions) error {
				if _, err := l.Open(ctx, "s"); err != nil {
					return err
				}
				return use(ctx)
			})
		}()
		return done
	}
	first := lend(t.Context(), func(context.Context) error { return nil })
	<-slow.read
	// Waiting for the first lease ends with the context.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := <-lend(ctx, func(context.Context) error { return nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Error("opened a session that is being reconciled", err)
	}
	began := make(chan struct{})
	second := lend(t.Context(), func(ctx context.Context) error {
		defer close(began)
		return s.db.Write(ctx, func(tx *store.Tx) error {
			return errors.Join(DiscardUsage(tx, op("run-1")), BeginUsage(tx, owner, op("run-2")))
		})
	})
	select {
	case <-began: // Too early, so the first lease now has a stale status.
	case <-time.After(20 * time.Millisecond):
	}
	close(slow.release)
	check(t, <-first)
	check(t, <-second)
	write(t, s, func(tx *store.Tx) error {
		return FinishUsage(tx, op("run-2"), &provider.Usage{InputTokens: tokens(5)})
	})
	if all, _ := usageOf(t, s, "mb-1"); all.Runs != 1 || all.Pending != 0 || *all.InputTokens != 5 {
		t.Fatal("lost the usage of a running turn", all)
	}
}

// The checkpoint says which reasoning level the turn really had.
func TestReconciliationComparesReasoning(t *testing.T) {
	for _, adopted := range []bool{false, true} {
		s, _, turns, c, g := scriptedAccount(t)
		c.Reasoning = provider.ReasoningHigh
		go func() {
			if x := <-turns; adopted {
				x.Lose(provider.NativeRunCompleted, "done")
			} else {
				x.Finish("done")
			}
		}()
		check(t, s.WithSelection(t.Context(), owner, c, g, func(ctx context.Context, l Sessions) error {
			session, err := l.Create(ctx, provider.SessionConfig{ID: "s"})
			check(t, err)
			_, err = session.Run(ctx, provider.RunRequest{RunID: "run-1", Input: "x"}, provider.Handlers{})
			if adopted {
				report, e := session.InspectRecovery(ctx)
				check(t, e)
				_, err = session.Adopt(ctx, provider.Adoption{RunID: report.RunID, EvidenceID: report.EvidenceID, FinalSequence: 1, Reconciled: true})
			}
			return err
		}))
		for _, level := range []provider.Reasoning{provider.ReasoningLow, provider.ReasoningHigh} {
			op := Operation{Choice: c, Session: "s", Run: "run-1"}
			op.Choice.Reasoning = level
			write(t, s, func(tx *store.Tx) error { return BeginUsage(tx, owner, op) })
			err := s.WithSelection(t.Context(), owner, c, g, func(ctx context.Context, l Sessions) error {
				_, err := l.Open(ctx, "s")
				return err
			})
			if level == provider.ReasoningHigh {
				check(t, err)
			} else if !errors.Is(err, errUsage) {
				t.Error("settled a turn with the checkpoint of another level", err)
			}
			if all, _ := usageOf(t, s, "mb-1"); (all.Runs == 1) != (level == provider.ReasoningHigh) {
				t.Error(level, all)
			}
			write(t, s, func(tx *store.Tx) error { return DiscardUsage(tx, op) })
		}
	}
}

func TestSessionsApplyCompaction(t *testing.T) {
	s, p, _, c, g := scriptedAccount(t)
	other := provider.CompactionSettings{ClaudeAutoCompactWindow: 150_000}
	old, err := p.CreateSession(t.Context(), provider.SessionConfig{ID: "old", Model: c.Model, Compaction: other})
	check(t, err)
	check(t, s.WithSelection(t.Context(), owner, c, g, func(ctx context.Context, l Sessions) error {
		_, err := l.Open(ctx, "old")
		check(t, err)
		created, err := l.Create(ctx, provider.SessionConfig{ID: "new", Compaction: other})
		check(t, err)
		for _, session := range []provider.Session{old, created} {
			if x, err := session.Config(ctx); err != nil || x.Compaction != (provider.CompactionSettings{}) {
				t.Error("a session does not follow the policy of its account", x.ID, x.Compaction, err)
			}
		}
		return nil
	}))
}

func TestOpenWithoutPendingUsageSkipsWrite(t *testing.T) {
	s, p, _, c, g := scriptedAccount(t)
	_, err := p.CreateSession(t.Context(), provider.SessionConfig{ID: "idle-s", Model: c.Model})
	check(t, err)
	// Hold the single SQLite writer busy in another goroutine; Open with no
	// pending usage must complete via db.Read without waiting for the writer.
	held := make(chan struct{})
	release := make(chan struct{})
	writerDone := make(chan error, 1)
	go func() {
		writerDone <- s.db.Write(t.Context(), func(tx *store.Tx) error {
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	defer func() {
		close(release)
		check(t, <-writerDone)
	}()

	check(t, s.WithSelection(t.Context(), owner, c, g, func(ctx context.Context, l Sessions) error {
		_, err := l.Open(ctx, "idle-s")
		return err
	}))
}

// A stays in a turn while B loses its worker. Before A finishes, C must be
// able to start and B must be able to reconcile and continue on the same account.
func TestLocalWorkerLoss(t *testing.T) {
	ctx := t.Context()
	started := make(chan *scripted.Turn, 1)
	p := scripted.New(func(turn *scripted.Turn) {
		switch turn.Request.RunID {
		case "long":
			started <- turn
		case "lost":
			turn.Lose(provider.NativeRunInterrupted, "")
		default:
			turn.Finish("done")
		}
	})
	s, _ := newAccounts(t, p.Open)
	k := register(t, s, "scripted")
	c, g := Choice{Account: k, Model: scripted.Model}, Grants{k: {scripted.Model: {}}}
	play := func(name id.Agent, runID string) error {
		return s.WithSelection(ctx, agent(name), c, g, func(ctx context.Context, l Sessions) error {
			var session provider.Session
			var err error
			if runID == "retry" {
				session, err = l.Open(ctx, string(name))
			} else {
				session, err = l.Create(ctx, provider.SessionConfig{ID: string(name)})
			}
			if err != nil {
				return err
			}
			_, err = session.Run(ctx, provider.RunRequest{RunID: runID, Input: "hello"}, provider.Handlers{})
			if runID == "lost" {
				return errors.Join(err, provider.ErrWorkerLost)
			}
			return err
		})
	}
	done := make(chan error, 1)
	go func() { done <- play("a", "long") }()
	var long *scripted.Turn
	select {
	case long = <-started:
	case err := <-done:
		t.Fatal("long turn did not start", err)
	}
	if err := play("b", "lost"); !errors.Is(err, provider.ErrSessionLost) || !errors.Is(err, provider.ErrWorkerLost) {
		t.Fatal("lost interruption evidence", err)
	}
	check(t, play("c", "new"))
	check(t, s.WithRecovery(ctx, k, "b", func(ctx context.Context, r Repair) error { return r.Rollback(ctx) }))
	check(t, play("b", "retry"))
	long.Finish("done")
	check(t, <-done)
}
