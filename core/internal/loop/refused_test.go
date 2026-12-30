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

// The provider can say why it does not accept the account. That stays with the problem,
// also after a restart, and not longer.
func TestRefusal(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	refused := func(refusal provider.Refusal) func(Status) bool {
		return func(st Status) bool {
			return st.Problem == AuthenticationRequired && st.Refusal == refusal && st.Run == "" && !st.Stuck
		}
	}
	x := w.ask(a, "one")
	err := error(&provider.RefusedError{Refusal: provider.OnHold})
	w.reason.Store(&err)
	x.Lose(provider.NativeRunInterrupted, "")
	w.resting(a, "on hold", refused(provider.OnHold))
	w.restart()
	w.resting(a, "on hold", refused(provider.OnHold))

	// The previous release knows only the problem.
	w.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE loops SET problem='model_unavailable' WHERE agent=?`, a.Agent)
		return err
	})
	if st := w.status(a); st.Problem != ModelUnavailable || st.Refusal != "" {
		t.Fatal(st)
	}
	w.resume(a)
	w.refuse(receive(t, w.turns), provider.NativeRunInterrupted)
	w.resting(a, "signed out", refused(""))

	// Before a turn is sent, too.
	w.fail(err)
	w.resume(a)
	w.resting(a, "on hold again", refused(provider.OnHold))
	w.move(a, w.second)
	w.resume(a)
	w.finish(a, receive(t, w.turns), "done")
	if st := w.status(a); st.Refusal != "" {
		t.Fatal(st)
	}
}

// The owner can choose another account while a turn runs. What the first one refuses then
// must not stop the second one.
func TestRefusalAfterSwitch(t *testing.T) {
	for _, err := range []error{&provider.RefusedError{Refusal: provider.OnHold}, provider.ErrLogin} {
		w := newWorld(t, nil)
		a := w.member()
		w.start()
		x := w.ask(a, "one")
		w.move(a, w.second)
		w.send(a, "two", team.Direct)
		w.reason.Store(&err)
		x.Lose(provider.NativeRunInterrupted, "")
		y := receive(t, w.turns)
		contains(t, "the prompt", y.Request.Input, true, "input one", "input two")
		if st := w.status(a); st.Choice.Account != w.second || st.Problem != "" || st.Refusal != "" {
			t.Fatal(st)
		}
		w.finish(a, y, "done")
	}
}

// The first account can also refuse when Core looks at the turn. Then the turn stays open,
// and the second account is not to blame for that either.
func TestRefusalInRecovery(t *testing.T) {
	for _, moved := range []bool{false, true} {
		w, x, _ := cut(t)
		if moved {
			w.move(x.Subject, w.second)
		}
		w.loop.accounts = brokenRepair{w.process, &provider.RefusedError{Refusal: provider.OnHold}}
		check(t, w.loop.recover(t.Context(), x.run, &slot{}))
		problem, refusal := AuthenticationRequired, provider.OnHold
		if moved {
			problem, refusal = ReconciliationRequired, ""
		}
		if st := w.status(x.Subject); st.Problem != problem || st.Refusal != refusal || !st.Stuck {
			t.Fatal(moved, st)
		}
	}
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

// While others still use the refused account, Core cannot look at the turn. That does
// not count as a try. The turn cannot be given up then, which would not work either.
func TestRefusedAccountBusy(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	x := w.ask(a, "one")
	w.occupied.Store(true)
	w.refuse(x, provider.NativeRunInterrupted)
	w.refusals(2)
	var tries int
	w.read(func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT attempts FROM repairs WHERE run=?`, x.Request.RunID).Scan(&tries)
	})
	if st := w.status(a); st.Stuck || st.Problem != AuthenticationRequired || tries != 0 {
		t.Fatal(st, tries)
	}
	free := time.Now()
	w.occupied.Store(false)
	w.resting(a, "settled", func(st Status) bool { return st.Problem == AuthenticationRequired && !st.Stuck && st.Run == "" })
	prompt(t, free)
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
	w.refusals(1)
	if st := w.status(a); st.Stuck || st.Problem != ReconciliationRequired || st.Waiting != Recovery {
		t.Fatal("offered before Core has tried again", st)
	}
}
