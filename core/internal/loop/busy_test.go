package loop

import (
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// refusals waits until the busy account has turned Core away so many more times.
func (w *world) refusals(n int32) {
	w.t.Helper()
	first := w.refused.Load()
	for deadline := time.Now().Add(10 * time.Second); w.refused.Load() < first+n; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			w.t.Fatal("does not try again", w.refused.Load()-first)
		}
	}
}

// prompt fails if something took longer than one delay for a busy account.
func prompt(t *testing.T, since time.Time) {
	t.Helper()
	if took := time.Since(since); took > busyDelay+2*time.Second {
		t.Fatal("came late", took)
	}
}

// An account that others use for the moment is not a failure of the agent.
func TestBusyAccount(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.occupied.Store(true)
	w.send(a, "one", team.Direct)
	w.refusals(4)
	if got := w.waiting(a); got != (wait{}) {
		t.Fatal("waits as after a failure", got)
	}
	if st := w.status(a); st.Activity != Working || st.Phase != Starting || st.Waiting != "" || st.Problem != "" {
		t.Fatal(st)
	}
	free := time.Now()
	w.occupied.Store(false)
	x := receive(t, w.turns)
	prompt(t, free)
	w.finish(a, x, "done")

	// Meanwhile it can be stopped like any other.
	w.occupied.Store(true)
	w.send(a, "two", team.Direct)
	w.refusals(1)
	w.pause(a)
	w.wait(a, "stopped", func(st Status) bool { return st.Phase == "" })
	w.occupied.Store(false)
	quiet(t, "a turn of a paused agent", w.turns)
}

// The end of a limit is asked for again soon, and the time after that is not longer.
func TestBusyAccountAtLimit(t *testing.T) {
	w := newWorld(t, nil)
	a := limited(w, time.Time{})
	before := w.waiting(a)
	w.occupied.Store(true)
	w.expire(a, time.Now())
	w.refusals(2)
	free := time.Now()
	w.occupied.Store(false)
	p := receive(t, w.probes)
	prompt(t, free)
	if now := w.waiting(a); now.attempts != before.attempts || now.reason != Limit {
		t.Fatal("counted as an answer", now, before)
	}
	p.limits <- limits(w.account, accounts.LimitWindow{ID: "week"})
	w.finish(a, receive(t, w.turns), "done")
}

// A computer that was suspended comes back to a later time, and timers do not notice.
func TestClockJump(t *testing.T) {
	w := newWorld(t, nil)
	w.loop.look = 50 * time.Millisecond
	a := limited(w, soon(time.Hour))
	quiet(t, "asked before the limit renews", w.probes)
	w.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE waits SET due=?, reset=1`, time.Now().UnixMilli())
		return err
	})
	receive(t, w.probes).limits <- limits(w.account, accounts.LimitWindow{ID: "week"})
	w.finish(a, receive(t, w.turns), "done")
}
