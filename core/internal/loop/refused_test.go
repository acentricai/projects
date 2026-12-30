package loop

import (
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// refuse ends a turn because the provider does not accept its account any more. That
// it was sent makes the difference: the provider has the turn now.
func (w *world) refuse(x *scripted.Turn, state provider.NativeRunState) {
	err := error(provider.ErrLogin)
	w.reason.Store(&err)
	x.Lose(state, "")
}

func (w *world) unsettled(a team.Subject) (open bool) {
	w.t.Helper()
	w.read(func(tx *store.Tx) (err error) { open, err = Unsettled(tx, []id.Agent{a.Agent}); return err })
	return open
}

// resting waits until Core leaves the turn alone, and checks that it does.
func (w *world) resting(a team.Subject, what string, ok func(Status) bool) {
	w.t.Helper()
	w.wait(a, what, func(st Status) bool { return st.Phase == "" && st.Recovering.IsZero() && ok(st) })
	n := w.repairs.Load()
	w.loop.signal()
	time.Sleep(100 * time.Millisecond)
	if now := w.repairs.Load(); now != n || !ok(w.status(a)) {
		w.t.Fatalf("Core went on: %d tries, then %d, %+v", n, now, w.status(a))
	}
}

// Core settles the turn by itself and still asks for a sign-in. With another account
// the conversation continues.
func TestRefusedAccount(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.finish(a, w.ask(a, "one"), "first answer")
	w.refuse(w.ask(a, "two"), provider.NativeRunInterrupted)
	w.resting(a, "settled", func(st Status) bool {
		return st.Problem == AuthenticationRequired && !st.Stuck && st.Run == "" && st.Inputs == 1
	})
	if n := w.repairs.Load(); w.unsettled(a) || n != 1 {
		t.Fatal("the turn is still open after", n)
	}
	w.move(a, w.second)
	x := w.ask(a, "three")
	contains(t, "the prompt", x.Request.Input, true, "input two", "input three")
	contains(t, "the new session", x.Request.Handoff.Preview(), true, "first answer")
	w.finish(a, x, "second answer")
}

// If Core cannot settle the turn, a person can give it up. That one try is enough, also
// after a restart. The problem with the account stays until somebody acts.
func TestRefusedAccountStuck(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.finish(a, w.ask(a, "one"), "first answer")
	x := w.ask(a, "two")
	w.refuse(x, provider.NativeRunUnknown)
	stuck := func(st Status) bool { return st.Stuck && st.Problem == AuthenticationRequired }
	w.resting(a, "stuck", stuck)
	if n := w.repairs.Load(); n != 1 {
		t.Fatal("tried", n, "times")
	}
	for range 2 {
		w.restart()
		w.resting(a, "stuck", stuck)
		if n := w.repairs.Load(); n != 0 {
			t.Fatal("a restart led to another try")
		}
	}
	check(t, w.abandon(id.Run(x.Request.RunID)))
	quiet(t, "a turn with the refused account", w.turns)
	w.resting(a, "waiting for a person", func(st Status) bool { return st.Problem == AuthenticationRequired && !st.Stuck })
	if w.unsettled(a) {
		t.Fatal("the turn is still open")
	}
	w.move(a, w.second)
	y := w.ask(a, "three")
	contains(t, "the prompt", y.Request.Input, true, "input two", "input three")
	w.finish(a, y, "second answer")
}

// A try that Core could not finish does not count, so a restart repeats it.
func TestRefusedAccountRestart(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	reached, release := faulttest.Block(t, "loop/undo/after-intent")
	w.refuse(w.ask(a, "one"), provider.NativeRunInterrupted)
	receive(t, reached)
	if w.status(a).Stuck {
		t.Fatal("offered during the try")
	}
	w.crash(release)
	w.resting(a, "settled", func(st Status) bool { return st.Problem == AuthenticationRequired && !st.Stuck && st.Run == "" })
}

// While others still use the refused account, nobody can look at the turn. That is no
// answer, but Core does not try for ever either.
func TestRefusedAccountBusy(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.occupied.Store(true)
	x := w.ask(a, "one")
	w.refuse(x, provider.NativeRunInterrupted)
	tries := func(n int) {
		t.Helper()
		w.wait(a, "tried", func(st Status) bool {
			var have int
			w.read(func(tx *store.Tx) error {
				return tx.QueryRow(`SELECT coalesce(max(attempts), 0) FROM repairs WHERE run=?`, x.Request.RunID).Scan(&have)
			})
			return have == n && st.Recovering.IsZero()
		})
	}
	now := func(attempts int) {
		w.write(func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE repairs SET due=0, attempts=? WHERE run=?`, attempts, x.Request.RunID)
			tx.AfterCommit(w.loop.signal)
			return err
		})
	}
	tries(1)
	if st := w.status(a); st.Stuck || st.Problem != AuthenticationRequired {
		t.Fatal(st)
	}
	now(triesBeforeStuck - 1)
	tries(triesBeforeStuck)
	now(triesBeforeStuck)
	w.resting(a, "stuck", func(st Status) bool { return st.Stuck && st.Problem == AuthenticationRequired })
	w.occupied.Store(false)
	now(1)
	w.resting(a, "settled", func(st Status) bool { return st.Problem == AuthenticationRequired && !st.Stuck && st.Run == "" })
}

// A person who resumes the agent, or writes to it, wants Core to look again at once.
func TestStuckTurnIsTriedAgain(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	x := w.ask(a, "one")
	w.refuse(x, provider.NativeRunUnknown)
	w.resting(a, "stuck", func(st Status) bool { return st.Stuck })
	repair := func() (attempts int, due int64) {
		w.read(func(tx *store.Tx) error {
			return tx.QueryRow(`SELECT attempts, due FROM repairs WHERE run=?`, x.Request.RunID).Scan(&attempts, &due)
		})
		return attempts, due
	}
	if _, due := repair(); due != 0 {
		t.Fatal("a message would have to wait", due)
	}
	w.send(a, "two", team.Direct)
	w.wait(a, "tried again", func(Status) bool { return w.repairs.Load() == 2 })
	w.resting(a, "stuck again", func(st Status) bool { return st.Stuck && st.Problem == ReconciliationRequired })
	w.occupied.Store(true)
	w.resume(a)
	w.wait(a, "tried", func(st Status) bool { n, _ := repair(); return n == 1 && st.Recovering.IsZero() })
	if st := w.status(a); st.Stuck || st.Problem != ReconciliationRequired || st.Waiting != Recovery {
		t.Fatal("offered before Core has tried again", st)
	}
}
