package loop

import (
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// lose ends a turn in a way that Core cannot settle.
func (w *world) lose(a team.Subject, x *scripted.Turn) id.Run {
	w.t.Helper()
	x.Lose(provider.NativeRunUnknown, "")
	st := w.wait(a, "stuck", func(st Status) bool { return st.Stuck })
	if st.Problem != ReconciliationRequired || string(st.Run) != x.Request.RunID {
		w.t.Fatal(st)
	}
	return st.Run
}

func (w *world) abandon(run id.Run) error {
	return w.loop.Abandon(w.t.Context(), run, func(*store.Tx, team.Subject) error { return nil })
}

// The conversation continues without the turn, in a new session. The model hears what
// the turn did, and gets its messages again.
func TestAbandon(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	x := w.ask(a, "one")
	w.finish(a, x, "first answer")
	y := w.ask(a, "two")
	close(called(t, w, y, "deploy").done)
	y.Say("lost words")
	run := w.lose(a, y)
	quiet(t, "a turn after one that is not settled", w.turns)
	check(t, w.abandon(run))
	z := receive(t, w.turns)
	if z.Config.ID == x.Config.ID {
		t.Fatal("used the session of the lost turn again")
	}
	contains(t, "the new session", z.Request.Handoff.Preview(), true, "input one", "first answer")
	contains(t, "the new session", z.Request.Handoff.Preview(), false, "input two", "lost words")
	contains(t, "the prompt", z.Request.Input, true, "input two", "interrupted", "test", "completed")
	if st := w.status(a); st.Problem != "" || st.Stuck {
		t.Fatal(st)
	}
	check(t, w.abandon(run)) // Settled by now, so it does not touch the next turn.
	w.finish(a, z, "second answer")
	equal(t, "states", states(w.inputs(a)), Delivered, Delivered)
	if v := w.ask(a, "three"); v.Config.ID != z.Config.ID {
		t.Fatal("did not stay in the new session")
	}
}

// The first turn has nothing before it.
func TestAbandonFirstTurn(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	x := w.ask(a, "one")
	check(t, w.abandon(w.lose(a, x)))
	y := receive(t, w.turns)
	if y.Config.ID == x.Config.ID || y.Request.Handoff != nil {
		t.Fatal(y.Config.ID, x.Config.ID, y.Request.Handoff)
	}
	contains(t, "the prompt", y.Request.Input, true, "input one")
}

// A pause stays, so that somebody can choose another account first. When the agent
// returns to the first account, it does not return to the session of the lost turn.
func TestAbandonAndSwitch(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	x := w.ask(a, "one")
	w.finish(a, x, "first answer")
	run := w.lose(a, w.ask(a, "two"))
	w.pause(a)
	check(t, w.abandon(run))
	quiet(t, "a turn of a paused agent", w.turns)
	w.move(a, w.second)
	w.resume(a)
	y := receive(t, w.turns)
	contains(t, "the second account", y.Request.Handoff.Preview(), true, "first answer")
	w.finish(a, y, "second answer")
	w.move(a, w.account)
	z := w.ask(a, "three")
	if z.Config.ID == x.Config.ID {
		t.Fatal("returned to the session of the lost turn")
	}
	contains(t, "the first account", z.Request.Handoff.Preview(), true, "first answer", "second answer")
}

func TestAbandonIsRefused(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	x := w.ask(a, "one")
	run := id.Run(x.Request.RunID)
	want(t, w.abandon(run), problem.Busy) // It runs.
	run = w.lose(a, x)
	want(t, w.abandon("other"), problem.NotFound)
	denied := func(_ *store.Tx, who team.Subject) error {
		if who.Agent != a.Agent {
			t.Error("asked about another agent", who)
		}
		return problem.Denied
	}
	want(t, w.loop.Abandon(t.Context(), run, denied), problem.Denied)
	w.leftover.Store(true)
	want(t, w.abandon(run), problem.Busy)
	w.leftover.Store(false)
	if st := w.status(a); !st.Stuck || st.Run != run {
		t.Fatal("changed something", st)
	}
	check(t, w.abandon(run))
	want(t, w.loop.Abandon(t.Context(), run, denied), problem.Denied) // Also when it is settled.
}

// Core tries for a while on its own, unless it finds out at once that this is no use.
func TestAbandonNeedsTries(t *testing.T) {
	w, x, _ := cut(t)
	try := func(n int) {
		t.Helper()
		w.write(func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO repairs(run, due, attempts) VALUES(?1, 0, ?2) ON CONFLICT(run) DO UPDATE SET attempts=?2`, x.run, n)
			return err
		})
	}
	try(triesBeforeStuck - 1)
	want(t, w.abandon(x.run), problem.Busy)
	if w.status(x.Subject).Stuck {
		t.Fatal("offered too early")
	}
	try(triesBeforeStuck)
	if !w.status(x.Subject).Stuck {
		t.Fatal("not offered")
	}
	if !w.loop.take(x) {
		t.Fatal("the agent is not free")
	}
	want(t, w.abandon(x.run), problem.Busy) // Core is looking at it.
	if w.status(x.Subject).Stuck {
		t.Fatal("offered during a repair")
	}
	w.loop.leave(x)
	check(t, w.abandon(x.run))
	if got := w.outcome(x); got != "rolled_back" {
		t.Fatal(got)
	}
	// A repair that was already planned finds nothing to do.
	w.loop.accounts = unexpectedRepair{w.process, t}
	check(t, w.loop.recover(t.Context(), x.run, &slot{}))
}

func TestAbandonBeforeRun(t *testing.T) {
	w, x, _ := cut(t)
	w.write(func(tx *store.Tx) error { return w.loop.halt(tx, x.Subject, ReconciliationRequired, "") })
	w.loop.tools = nil
	want(t, w.abandon(x.run), problem.Busy)
}

// While a turn is given up, nothing else happens with the agent. Afterwards it goes on.
func TestAbandonAlone(t *testing.T) {
	for _, point := range abandonPoints {
		t.Run(point, func(t *testing.T) {
			w := newWorld(t, nil)
			a := w.member()
			w.start()
			run := w.lose(a, w.ask(a, "one"))
			reached, release := faulttest.Block(t, point)
			done := make(chan error, 1)
			go func() { done <- w.abandon(run) }()
			receive(t, reached)
			if point == abandonPoints[0] {
				want(t, w.abandon(run), problem.Busy)
			}
			w.resume(a)
			w.send(a, "two", team.Direct)
			quiet(t, "a turn started meanwhile", w.turns)
			release()
			check(t, receive(t, done))
			contains(t, "the prompt", receive(t, w.turns).Request.Input, true, "input one", "input two")
		})
	}
}

// The screens of a member hear that its subagent is stuck, and that it continues. The
// member itself is paused, so that nothing it does announces that.
func TestAbandonSubagent(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	b := w.helper(a)
	w.pause(a)
	w.start()
	h := w.loop.log.Hints()
	defer h.Close()
	listed := func(want ...id.Run) bool {
		var got []id.Run
		w.read(func(tx *store.Tx) error {
			all, err := w.loop.StuckTurns(tx)
			for _, x := range all {
				if x.Agent != b.Agent {
					t.Error("another agent", x)
				}
				got = append(got, x.Run)
			}
			return err
		})
		return len(got) == len(want) && (len(got) == 0 || got[0] == want[0])
	}
	x := w.ask(b, "one")
	if !listed() {
		t.Fatal("a turn that runs is not stuck")
	}
	x.Lose(provider.NativeRunUnknown, "")
	run := id.Run(x.Request.RunID)
	w.told(h, b, "stuck", func(Status) bool { return listed(run) })
	check(t, w.abandon(run))
	w.told(h, b, "free", func(Status) bool { return listed() })
	y := receive(t, w.turns)
	contains(t, "the prompt", y.Request.Input, true, "input one")
	w.finish(b, y, "done")
}

// The time is when somebody decided, not when the turn last did something.
func TestAbandoned(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	b, other := w.helper(a), w.member()
	w.start()
	list := func(from, to time.Time, agents ...id.Agent) (out []AbandonedTurn) {
		t.Helper()
		w.read(func(tx *store.Tx) (err error) { out, err = Abandoned(tx, agents, from, to); return err })
		return out
	}
	var never time.Time
	give := func(who team.Subject) AbandonedTurn {
		t.Helper()
		run := w.lose(who, w.ask(who, "one"))
		if got := list(never, never, who.Agent); len(got) != 0 {
			t.Fatal("listed before somebody decided", got)
		}
		w.pause(who)
		time.Sleep(5 * time.Millisecond)
		began := time.Now().Truncate(time.Millisecond)
		check(t, w.abandon(run))
		got := list(never, never, who.Agent)
		if len(got) != 1 || got[0].Run != run || got[0].Agent != who.Agent || got[0].At.Before(began) || got[0].At.After(time.Now()) {
			t.Fatal(began, got)
		}
		return got[0]
	}
	x := give(a)
	y := give(b)
	give(other)
	equal(t, "both", list(never, never, a.Agent, b.Agent), x, y)
	equal(t, "from the second", list(y.At, never, a.Agent, b.Agent), y)
	equal(t, "before the second", list(never, y.At, a.Agent, b.Agent), x)
}

// After a rollback, the previous release works with the same database. It does not know
// the time, so the last event has to do.
func TestAbandonedByPreviousRelease(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.write(func(tx *store.Tx) error {
		for _, q := range []string{
			`INSERT INTO turns(run, agent, session, provider, account, model, reasoning, persistent, state) VALUES(?1, ?2, 's', 'scripted', ?3, 'm', '', 0, 'uncertain')`,
			`INSERT INTO transcript(agent, run, sequence, at, event) VALUES(?2, ?1, 0, 1000, '{}'), (?2, ?1, 1, 2000, '{}')`,
			`UPDATE turns SET state='rolled_back' WHERE run=?1 AND state='uncertain'`,
			`UPDATE turns SET abandoned=1 WHERE run=?1`,
		} {
			if _, err := tx.Exec(q, "old", a.Agent, w.account); err != nil {
				return err
			}
		}
		got, err := Abandoned(tx, []id.Agent{a.Agent}, time.Time{}, time.Time{})
		equal(t, "turns", got, AbandonedTurn{Run: "old", Agent: a.Agent, At: time.UnixMilli(2000).UTC()})
		return err
	})
}

var abandonPoints = []string{"loop/abandon/before-save", "loop/abandon/after-save"}

// If Core stops meanwhile, the turn is either given up, or it can still be.
func TestCrashDuringAbandon(t *testing.T) {
	for _, point := range abandonPoints {
		t.Run(point, func(t *testing.T) {
			w := newWorld(t, nil)
			a := w.member()
			w.start()
			w.finish(a, w.ask(a, "one"), "first answer")
			x := w.ask(a, "two")
			run := w.lose(a, x)
			reached, release := faulttest.Block(t, point)
			done := make(chan error, 1)
			go func() { done <- w.abandon(run) }()
			receive(t, reached)
			w.crash(release)
			receive(t, done)
			if point == abandonPoints[0] {
				// It is stuck as before. Until Run has begun, giving it up is refused.
				w.wait(a, "stuck", func(st Status) bool {
					w.loop.mu.Lock()
					defer w.loop.mu.Unlock()
					return st.Stuck && st.Run == run && w.loop.tools != nil
				})
				check(t, w.abandon(run))
			}
			y := receive(t, w.turns)
			if y.Config.ID == x.Config.ID {
				t.Fatal("used the session of the lost turn again")
			}
			contains(t, "the new session", y.Request.Handoff.Preview(), true, "first answer")
			w.finish(a, y, "second answer")
			equal(t, "states", states(w.inputs(a)), Delivered, Delivered)
		})
	}
}

func TestStuckTurnsUsesPartialIndex(t *testing.T) {
	w := newWorld(t, nil)
	var plan []string
	check(t, w.db.Read(t.Context(), func(tx *store.Tx) error {
		rows, err := tx.Query(`EXPLAIN QUERY PLAN SELECT run FROM turns WHERE state IN ('active', 'uncertain') AND state='uncertain' ORDER BY +number`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				return err
			}
			plan = append(plan, detail)
		}
		return rows.Err()
	}))
	joined := strings.Join(plan, "; ")
	if !strings.Contains(joined, "turns_unfinished") {
		t.Fatalf("StuckTurns query fell off turns_unfinished partial index: %s", joined)
	}
}
