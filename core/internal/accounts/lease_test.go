package accounts

import (
	"context"
	"errors"
	"testing"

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
				err := s.WithRecovery(t.Context(), c.Account, "s", func(context.Context, Repair) error { return provider.ErrWorkerLost })
				if !errors.Is(err, provider.ErrWorkerLost) {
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
