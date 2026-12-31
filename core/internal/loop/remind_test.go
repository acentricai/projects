package loop

import (
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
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

// background starts a command that goes on after the turn. The function lets it end,
// with a result for the agent.
func (w *world) background(a team.Subject, ref string) (end func()) {
	time.Sleep(3 * time.Millisecond)
	w.command.Store(a.Agent, time.Now())
	time.Sleep(3 * time.Millisecond)
	return func() {
		w.t.Helper()
		w.command.Delete(a.Agent)
		w.write(func(tx *store.Tx) error {
			return w.loop.Enqueue(tx, a.Agent, Input{Key: "result-" + ref, Kind: KindBash, Delivery: team.Notice, Text: "42", Bash: &Bash{Ref: ref, Exit: "0", Duration: "45s"}})
		})
	}
}

// A command that the agent started after the message brings another turn, so there is
// nothing to report before that one ends.
func TestReminderCommand(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	server := w.background(a, "b1")
	w.message(a, "m1", "human", team.Direct)
	receive(t, w.turns).Finish("42")
	y := receive(t, w.turns)
	contains(t, "the reminder despite an old command", y.Request.Input, true, "since m1 reached you")
	w.finish(a, y, "done")
	server()
	w.finish(a, receive(t, w.turns), "done")

	for ref, answered := range map[string]bool{"m2": false, "m3": true} {
		w.message(a, ref, "human", team.Direct)
		x := receive(t, w.turns)
		end := w.background(a, "for-"+ref)
		w.finish(a, x, "Waiting")
		w.message(a, "from-manager-"+ref, "manager", team.Direct)
		w.finish(a, receive(t, w.turns), "Still waiting")
		quiet(t, "a reminder while the command runs", w.turns)
		w.restart()
		end()
		x = receive(t, w.turns)
		contains(t, "the result", x.Request.Input, true, "42")
		contains(t, "the result", x.Request.Input, false, "without sending the human")
		if answered {
			w.tell()
			w.finish(a, x, "Sent")
			continue
		}
		x.Finish("42")
		x = receive(t, w.turns)
		contains(t, "the reminder", x.Request.Input, true, "since m2 reached you")
		w.finish(a, x, "done")
	}
	quiet(t, "another reminder", w.turns)
	if all := w.reminders(a); len(all) != 2 {
		t.Fatal(all)
	}
}

// The result can come just before the turn ends. The model gets it with the next one.
func TestReminderResultWaits(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.message(a, "m1", "human", team.Direct)
	x := receive(t, w.turns)
	end := w.background(a, "b1")
	reached, release := faulttest.Block(t, "loop/run/returned")
	x.Finish("Waiting")
	receive(t, reached)
	end()
	release()
	x = receive(t, w.turns)
	contains(t, "the result", x.Request.Input, false, "without sending the human")
	x.Finish("42")
	x = receive(t, w.turns)
	contains(t, "the reminder", x.Request.Input, true, "since m1 reached you")
	w.finish(a, x, "done")
}

// A question that has nothing to do with the running command gets its reminder at once.
// The one before still waits for the command.
func TestReminderWhileOlderWaits(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.message(a, "m1", "human", team.Direct)
	x := receive(t, w.turns)
	end := w.background(a, "b1")
	w.finish(a, x, "Waiting")
	w.message(a, "m2", "human", team.Direct)
	receive(t, w.turns).Finish("42")
	x = receive(t, w.turns)
	contains(t, "the reminder", x.Request.Input, true, "since m2 reached you")
	w.finish(a, x, "done")
	archived := a
	archived.Archived = true // A turn can settle after that.
	w.write(func(tx *store.Tx) error { return w.loop.remind(tx, archived) })
	end()
	receive(t, w.turns).Finish("42")
	x = receive(t, w.turns)
	contains(t, "the reminder", x.Request.Input, true, "since m1 reached you")
	w.finish(a, x, "done")

	// The clock can go back.
	w.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE inputs SET at=0 WHERE key LIKE 'reminder:%'`)
		return err
	})
	w.message(a, "m3", "human", team.Direct)
	receive(t, w.turns).Finish("42")
	x = receive(t, w.turns)
	contains(t, "the reminder", x.Request.Input, true, "since m3 reached you")
	w.finish(a, x, "done")
	quiet(t, "another reminder", w.turns)
}

// A subagent counts from what its parent last wrote to it. It can end without a report.
// Nothing else would wake the parent then.
func TestReminderSubagent(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	b := w.helper(a)
	w.start()
	delegate := func(ref string) (x *scripted.Turn) {
		w.message(b, "task-"+ref, "parent", team.Direct)
		x = receive(t, w.turns)
		contains(t, "the task", x.Request.Input, true, "What about task-"+ref)
		time.Sleep(3 * time.Millisecond)
		return x
	}
	reminded := func(ref string) {
		t.Helper()
		x := receive(t, w.turns)
		contains(t, "the reminder", x.Request.Input, true, "since "+ref+" reached you")
		w.finish(a, x, "done")
	}

	old := delegate("old")
	w.message(a, "m1", "human", team.Direct)
	receive(t, w.turns).Finish("42")
	reminded("m1")
	w.finish(b, old, "done")
	quiet(t, "another reminder", w.turns)

	// It goes on after its own command, and then ends without a report.
	w.message(a, "m2", "human", team.Direct)
	x := receive(t, w.turns)
	y := delegate("two")
	w.finish(a, x, "Waiting")
	end := w.background(b, "b1")
	w.finish(b, y, "Waiting")
	quiet(t, "a reminder while the subagent waits", w.turns)
	end()
	y = receive(t, w.turns)
	quiet(t, "a reminder while the subagent works", w.turns)
	y.Finish("done")
	reminded("m2")

	// It reports.
	w.message(a, "m3", "human", team.Direct)
	x = receive(t, w.turns)
	y = delegate("three")
	w.finish(a, x, "Waiting")
	w.message(a, "report", string(b.Agent), team.Direct)
	x = receive(t, w.turns)
	contains(t, "the report", x.Request.Input, false, "without sending the human")
	w.finish(b, y, "done")
	if all := w.reminders(a); len(all) != 2 {
		t.Fatal("reminded during a turn", all)
	}
	x.Finish("42")
	reminded("m3")

	// Nobody knows when a paused one goes on.
	w.message(a, "m4", "human", team.Direct)
	x = receive(t, w.turns)
	delegate("four")
	w.pause(b)
	x.Finish("Waiting")
	reminded("m4")
	if all := w.reminders(a); len(all) != 4 {
		t.Fatal(all)
	}
}

// At a limit a subagent goes on by itself. With another choice it no longer does.
func TestReminderSubagentReady(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	b := w.helper(a)
	w.start()
	w.message(a, "m1", "human", team.Direct)
	x := receive(t, w.turns)
	time.Sleep(3 * time.Millisecond)
	w.message(b, "task", "parent", team.Direct)
	y := receive(t, w.turns)
	var limit error = &provider.LimitError{Kind: provider.UsageLimit, ResetsAt: soon(time.Hour)}
	w.reason.Store(&limit)
	y.Lose(provider.NativeRunInterrupted, "")
	w.wait(b, "limited", func(st Status) bool { return st.Phase == "" && st.Waiting == Limit && st.Inputs == 1 })
	w.finish(a, x, "Waiting")
	quiet(t, "a reminder while the subagent waits for the reset", w.turns)

	w.write(func(tx *store.Tx) error { return w.loop.ChoiceChanged(tx, []id.Agent{b.Agent}) })
	w.message(a, "m2", "manager", team.Direct)
	receive(t, w.turns).Finish("done")
	x = receive(t, w.turns)
	contains(t, "the reminder", x.Request.Input, true, "since m1 reached you")
	w.finish(a, x, "done")
	if st := w.status(b); st.Waiting != Ready || st.Inputs != 1 {
		t.Fatal(st)
	}
}
