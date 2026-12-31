package loop

import (
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// message stores a message for an agent, such as m1 from the human.
func (w *world) message(a team.Subject, ref, from string, d team.Delivery) {
	w.t.Helper()
	w.write(func(tx *store.Tx) error {
		return w.loop.Enqueue(tx, a.Agent, Input{Key: "message-" + ref, Kind: KindMessage, Delivery: d, Ref: ref, From: from, Text: "What about " + ref + "?"})
	})
}

// tell is a message to the person. The pauses keep the times apart.
func (w *world) tell() {
	time.Sleep(3 * time.Millisecond)
	w.sentAt.Store(time.Now().UnixMilli())
	time.Sleep(3 * time.Millisecond)
}

func (w *world) reminders(a team.Subject) (all []string) {
	w.t.Helper()
	for _, in := range w.inputs(a) {
		if in.Kind == KindSystem && strings.Contains(in.Text, "without sending the human a message") {
			all = append(all, in.Text)
		}
	}
	return all
}

// A model can put its answer into the final response, where nobody sees it. It gets one
// reminder, and no more than that.
func TestReminder(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.message(a, "m1", "human", team.Direct)
	x := receive(t, w.turns)
	contains(t, "the message", x.Request.Input, true, `note="Only send_message reaches them`)
	w.message(a, "m2", "human", team.Direct)
	x.Record(receive(t, x.Steers))
	x.Finish("42")
	y := receive(t, w.turns)
	contains(t, "the reminder", y.Request.Input, true, "since m1 reached you", "`send_message`")
	contains(t, "the reminder", y.Request.Input, false, "What about")
	w.finish(a, y, "42 again")
	quiet(t, "a second reminder", w.turns)

	w.message(a, "m3", "human", team.Direct)
	x = receive(t, w.turns)
	w.tell()
	w.finish(a, x, "Sent")
	quiet(t, "a reminder after an answer", w.turns)

	// Nobody but the person is meant, and only what they wrote themselves.
	for ref, d := range map[string]team.Delivery{"m4": team.Direct, "m5": team.Notice} {
		w.message(a, ref, "manager", d)
		w.finish(a, receive(t, w.turns), "done")
	}
	w.finish(a, w.ask(a, "from Core"), "done")
	quiet(t, "a reminder about others", w.turns)
	if all := w.reminders(a); len(all) != 1 {
		t.Fatal(all)
	}
}

// A message can come in while the agent answers the one before. That answer does not
// count for it, although it is newer.
func TestReminderReplyOnItsWay(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	for _, answered := range []bool{false, true} {
		w.message(a, "m1", "human", team.Direct)
		x := receive(t, w.turns)
		w.message(a, "m2", "human", team.Direct)
		second := receive(t, x.Steers)
		w.tell()
		x.Record(second)
		if answered {
			w.tell()
		}
		x.Finish("done")
		if answered {
			w.settled(a)
			if all := w.reminders(a); len(all) != 1 { // From the first round.
				t.Fatal(all)
			}
			return
		}
		y := receive(t, w.turns)
		contains(t, "the reminder", y.Request.Input, true, "since m2 reached you")
		w.finish(a, y, "done")
		w.write(func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE inputs SET key='old-' || key WHERE agent=?`, a.Agent)
			return err
		})
	}
}

// After an interruption the message comes back anyway. What the agent sent before that
// still counts.
func TestReminderAfterInterruption(t *testing.T) {
	for _, answered := range []bool{false, true} {
		w := newWorld(t, nil)
		a := w.member()
		w.start()
		w.message(a, "m1", "human", team.Direct)
		x := receive(t, w.turns)
		if answered {
			w.tell()
		}
		x.Lose(provider.NativeRunInterrupted, "")
		y := receive(t, w.turns)
		contains(t, "the next turn", y.Request.Input, true, "What about m1?")
		if all := w.reminders(a); len(all) != 0 {
			t.Fatal(all)
		}
		y.Finish("done")
		if answered {
			w.settled(a)
			if all := w.reminders(a); len(all) != 0 {
				t.Fatal(all)
			}
			continue
		}
		z := receive(t, w.turns)
		contains(t, "the reminder", z.Request.Input, true, "since m1 reached you")
		w.finish(a, z, "done")
	}
}

// The reminder is stored with the commit, so a crash neither loses nor repeats it.
func TestReminderCrash(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.message(a, "m1", "human", team.Direct)
	x := receive(t, w.turns)
	x.Lose(provider.NativeRunCompleted, "42") // Recovery finishes the turn.
	y := receive(t, w.turns)
	contains(t, "the reminder", y.Request.Input, true, "since m1 reached you")
	w.restart()
	z := receive(t, w.turns)
	contains(t, "the reminder", z.Request.Input, true, "since m1 reached you")
	w.finish(a, z, "done")
	w.restart()
	quiet(t, "another reminder", w.turns)
	if all := w.reminders(a); len(all) != 1 {
		t.Fatal(all)
	}
}

// A reminder does not continue an agent that somebody has paused.
func TestReminderPaused(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.message(a, "m1", "human", team.Direct)
	x := receive(t, w.turns)
	reached, release := faulttest.Block(t, "loop/run/returned")
	x.Finish("42")
	receive(t, reached)
	w.pause(a)
	release()
	w.wait(a, "paused", func(st Status) bool { return st.Phase == "" && st.Activity == Paused && st.Inputs == 1 })
	quiet(t, "a turn of a paused agent", w.turns)
	w.resume(a)
	y := receive(t, w.turns)
	contains(t, "the reminder", y.Request.Input, true, "since m1 reached you")
	w.finish(a, y, "done")
}
