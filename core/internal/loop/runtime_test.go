package loop

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// called lets the model call a tool, which the test then ends.
func called(t *testing.T, w *world, x *scripted.Turn, name string) gate {
	t.Helper()
	go x.Call(provider.ToolCall{ID: name, Name: "test"})
	return receive(t, w.tools.(gates))
}

func quiet[T any](t *testing.T, what string, c <-chan T) {
	t.Helper()
	select {
	case <-c:
		t.Fatal(what)
	case <-time.After(60 * time.Millisecond):
	}
}

func TestSteering(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.send(a, "start", team.Direct)
	w.start()
	x := receive(t, w.turns)
	w.send(a, "first", team.Notice)
	first := receive(t, x.Steers)
	// The first is not recorded yet. More inputs wait and go together, and Run is
	// not called again.
	w.send(a, "next", team.Direct)
	w.send(a, "last", team.Notice)
	quiet(t, "two steers at once", x.Steers)
	x.Record(first)
	both := receive(t, x.Steers)
	if !strings.HasSuffix(first.Text, "input first\n</system>") || both.MessageID != "next" || !strings.HasSuffix(both.Text, "input last\n</system>") {
		t.Fatal(first, both)
	}
	x.Record(both)
	tool := called(t, w, x, "one")
	w.send(a, "wait", team.Notice)
	quiet(t, "a notice released a tool", tool.release)
	quiet(t, "a notice came before the result of a tool", x.Steers)
	close(tool.done)
	x.Record(receive(t, x.Steers))
	tool = called(t, w, x, "two")
	w.send(a, "redirect", team.Direct)
	direct := receive(t, x.Steers)
	receive(t, tool.release)
	x.Record(direct)
	x.Finish("done")
	w.settled(a)

	inputs := w.inputs(a)
	if len(inputs) != 6 || inputs[2].Position != inputs[3].Position || inputs[2].Head != "next" {
		t.Fatal(inputs)
	}
	for _, in := range inputs {
		if in.State != Delivered || string(in.Run) != x.Request.RunID {
			t.Fatal(in)
		}
	}
	log := w.transcript(a)
	if len(log) != 10 || len(log[2].Origins) != 2 || log[2].Origins[1].Key != "last" {
		t.Fatal(log)
	}
	for i, text := range map[int]string{4: "completed", 7: "released"} {
		if r, ok := log[i].Event.Item.(provider.ToolFinished); !ok || r.Result.Text != text {
			t.Fatal(i, log[i])
		}
	}
}

// The model can call a tool after it accepted a steer, but before it recorded it.
// The steer waits for the tool, so the tool must not wait.
func TestSteerBeforeTool(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.send(a, "start", team.Direct)
	x := receive(t, w.turns)
	w.send(a, "redirect", team.Direct)
	redirect := receive(t, x.Steers)
	receive(t, called(t, w, x, "one").release)
	x.Record(redirect)
	tool := called(t, w, x, "two")
	w.send(a, "notice", team.Notice)
	quiet(t, "the release went on after the steer was recorded", tool.release)
	close(tool.done)
	x.Record(receive(t, x.Steers))
	x.Finish("done")
	w.settled(a)
}

func TestInterruption(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.send(a, "one", team.Direct)
	x := receive(t, w.turns)
	close(called(t, w, x, "first").done)
	w.wait(a, "thinking", func(st Status) bool { return st.Phase == Inference })
	called(t, w, x, "second")
	w.pause(a)
	w.send(a, "notice", team.Notice)
	if st := w.wait(a, "stopped", func(st Status) bool { return st.Phase == "" }); st.Activity != Paused || st.Problem != "" || st.Inputs != 2 {
		t.Fatal("a notice continued a paused agent", st)
	}
	log := w.transcript(a)
	if len(log) != 5 || log[4].Outcome != "rolled_back" || !log[4].Event.Item.(provider.ToolFinished).Result.IsError {
		t.Fatal(log)
	}
	w.send(a, "different", team.Direct)
	y := receive(t, w.turns)
	text := y.Request.Input
	if y.Config.ID != x.Config.ID || !strings.Contains(text, "completed") || !strings.Contains(text, "Turn interrupted") || !strings.HasSuffix(text, "input different\n</system>") {
		t.Fatal(text)
	}
	// Continue at once, while the callbacks of the turn may still run.
	w.pause(a)
	w.resume(a)
	z := receive(t, w.turns)
	if z.Request.Input != text {
		t.Fatal("the continuation contains itself", z.Request.Input)
	}
	z.Finish("done")
	w.settled(a)
	w.send(a, "new", team.Notice)
	last := receive(t, w.turns)
	if strings.Contains(last.Request.Input, "interrupted") || last.Config.ID != x.Config.ID {
		t.Fatal("the interruption was repeated after a commit", last.Request.Input)
	}
	last.Finish("done")
	w.settled(a)
}

func TestRevocation(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	var b team.Subject
	w.write(func(tx *store.Tx) (err error) {
		b, err = w.team.CreateSubagent(tx, a, team.NewSubagent{Name: "helper"})
		return err
	})
	grant := func(next accounts.Grants) {
		t.Helper()
		w.write(func(tx *store.Tx) error {
			before := w.grants
			w.grants = next
			check(t, w.team.SetGrants(tx, a.Project, next))
			all, err := team.Agents(tx, a.Project)
			check(t, err)
			return w.loop.GrantsChanged(tx, all, before, next)
		})
	}
	allowed := w.grants
	w.busy.Store(1) // A failure before anything is sent is tried again.
	w.start()
	w.send(a, "root", team.Direct)
	w.send(b, "child", team.Direct)
	x, y := receive(t, w.turns), receive(t, w.turns)
	if x.Config.ID == y.Config.ID || x.Request.Input == y.Request.Input {
		t.Fatal("two agents share a conversation")
	}
	if !strings.Contains(x.Request.Input, "root") {
		x, y = y, x
	}
	// Persistent work is not in use here, so both turns go on.
	grant(accounts.Grants{w.account: {scripted.Model: {DisablePersistent: true}}})
	w.send(a, "ping", team.Notice)
	x.Record(receive(t, x.Steers))
	grant(nil)
	w.stopped(a, SelectionDenied)
	w.stopped(b, SelectionDenied)
	receive(t, x.Done())
	receive(t, y.Done())
	grant(allowed)
	x, y = receive(t, w.turns), receive(t, w.turns)
	x.Finish("done")
	y.Finish("done")
	w.settled(a)
	w.settled(b)
}

// Grants give a stopped agent another chance only if they change something for it.
func TestGrantsForStoppedAgent(t *testing.T) {
	low := []provider.Reasoning{provider.ReasoningLow}
	type rules = map[string]*accounts.ModelGrant
	for _, tc := range []struct {
		what          string
		choice        accounts.Choice
		before, after rules
		again         bool
	}{
		{"its model is allowed again", accounts.Choice{}, rules{}, rules{scripted.Model: {}}, true},
		{"its model is still not allowed", accounts.Choice{}, rules{"other": {}}, rules{}, false},
		{"another model", accounts.Choice{}, rules{scripted.Model: {}}, rules{scripted.Model: {}, "other": {}}, false},
		{"its level is allowed again", accounts.Choice{Reasoning: provider.ReasoningLow}, rules{scripted.Model: {DisabledReasoning: low}}, rules{scripted.Model: {}}, true},
		{"another level", accounts.Choice{Reasoning: provider.ReasoningLow}, rules{scripted.Model: {DisabledReasoning: low, DisablePersistent: true}}, rules{scripted.Model: {DisabledReasoning: low}}, false},
	} {
		for _, p := range []Problem{SelectionDenied, ModelUnavailable, AuthenticationRequired} {
			w := newWorld(t, nil)
			a := w.member()
			w.write(func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE agents SET reasoning=? WHERE id=?`, tc.choice.Reasoning, a.Agent)
				return err
			})
			w.halt(a, p)
			w.write(func(tx *store.Tx) error {
				return w.loop.GrantsChanged(tx, []id.Agent{a.Agent}, accounts.Grants{w.account: tc.before}, accounts.Grants{w.account: tc.after})
			})
			again := tc.again && p != AuthenticationRequired
			if got := w.status(a).Problem; (got == "") != again || got != "" && got != p {
				t.Errorf("%s: %s became %q", tc.what, p, got)
			}
		}
	}
}

func TestStillAllowed(t *testing.T) {
	grants := func(g *accounts.ModelGrant) accounts.Grants { return accounts.Grants{"a": {"m": g}} }
	low := []provider.Reasoning{provider.ReasoningLow}
	for _, tc := range []struct {
		what          string
		choice        accounts.Choice
		before, after *accounts.ModelGrant
		want          bool
	}{
		{"the same", accounts.Choice{}, &accounts.ModelGrant{}, &accounts.ModelGrant{}, true},
		{"the model is gone", accounts.Choice{}, &accounts.ModelGrant{}, nil, false},
		{"another level", accounts.Choice{Reasoning: provider.ReasoningHigh}, &accounts.ModelGrant{}, &accounts.ModelGrant{DisabledReasoning: low}, true},
		{"this level", accounts.Choice{Reasoning: provider.ReasoningLow}, &accounts.ModelGrant{}, &accounts.ModelGrant{DisabledReasoning: low}, false},
		{"perhaps the default level", accounts.Choice{}, &accounts.ModelGrant{}, &accounts.ModelGrant{DisabledReasoning: low}, false},
		{"not the default level", accounts.Choice{}, &accounts.ModelGrant{DisabledReasoning: low}, &accounts.ModelGrant{DisabledReasoning: low}, true},
		{"persistent work", accounts.Choice{Persistent: true}, &accounts.ModelGrant{}, &accounts.ModelGrant{DisablePersistent: true}, false},
	} {
		tc.choice.Account, tc.choice.Model = "a", "m"
		if got := stillAllowed(tc.choice, grants(tc.before), grants(tc.after)); got != tc.want {
			t.Errorf("%s: %v", tc.what, got)
		}
	}
}

func TestPausedRestart(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.send(a, "original", team.Direct)
	x := receive(t, w.turns)
	called(t, w, x, "one")
	w.pause(a)
	w.wait(a, "stopped", func(st Status) bool { return st.Phase == "" })
	w.restart()
	w.send(a, "later", team.Notice)
	quiet(t, "a paused agent started", w.turns)
	if st := w.status(a); st.Activity != Paused {
		t.Fatal(st)
	}
	w.resume(a)
	y := receive(t, w.turns)
	text := y.Request.Input
	if y.Config.ID != x.Config.ID || !strings.Contains(text, "input original") || !strings.Contains(text, "Turn interrupted") || !strings.HasSuffix(text, "input later\n</system>") {
		t.Fatal(text)
	}
	y.Finish("done")
	w.settled(a)
}

// A cancelled turn keeps its agent until its last callback has returned and the
// turn is settled. A message in between ends the pause, but does not start a
// second turn beside it.
func TestLoopOwnership(t *testing.T) {
	w := newWorld(t, nil)
	a, b := w.member(), w.member()
	w.start()
	w.send(a, "one", team.Direct)
	x := receive(t, w.turns)
	w.send(b, "other", team.Direct)
	y := receive(t, w.turns)
	reached, release := faulttest.Block(t, "loop/run/returned")
	w.pause(a)
	receive(t, reached)
	if st := w.status(a); st.Activity != Paused || string(st.Run) != x.Request.RunID {
		t.Fatal(st)
	}
	w.send(a, "two", team.Direct)
	if st := w.status(a); st.Activity != Working {
		t.Fatal("the message did not end the pause", st)
	}
	quiet(t, "a second turn began before the first was settled", w.turns)
	release()
	z := receive(t, w.turns)
	// The cancel of the first turn arrives again, late. It must not reach this one.
	w.write(func(tx *store.Tx) error { return w.loop.Interrupt(tx, []id.Run{id.Run(x.Request.RunID)}) })
	quiet(t, "a late cancel ended the next turn", z.Done())
	quiet(t, "the cancel ended the turn of another agent", y.Done())
	z.Finish("done")
	y.Finish("done")
	w.settled(a)
	w.settled(b)
	equal(t, "states", states(w.inputs(a)), Delivered, Delivered)
}

// A reader whose transaction began before the turn was settled sees the whole agent as
// it was then. Otherwise a pause would look like an unknown outcome for a moment.
func TestStatusWhileSettling(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.send(a, "one", team.Direct)
	receive(t, w.turns)
	reached, release := faulttest.Block(t, "loop/settle/after-uncertain")
	w.pause(a)
	receive(t, reached)
	w.read(func(tx *store.Tx) error {
		look := func() Status {
			all, err := w.loop.Status(tx, []id.Agent{a.Agent})
			check(t, err)
			return all[a.Agent]
		}
		before := look()
		if before.Activity != Paused || before.Phase != Settling || before.Problem != "" || before.Waiting != "" || before.Inputs != 0 {
			t.Fatal(before)
		}
		release()
		w.wait(a, "settled", func(st Status) bool { return st.Phase == "" && st.Run == "" && st.Inputs == 1 })
		if after := look(); after != before {
			t.Fatal(after)
		}
		return nil
	})
}

// The choice of the running turn is not the saved one. New inputs wait for the
// turn with the new choice, and the running turn is not disturbed.
func TestChoiceDuringTurn(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.send(a, "one", team.Direct)
	x := receive(t, w.turns)
	w.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agents SET reasoning='high', revision=revision+1 WHERE id=?`, a.Agent)
		return err
	})
	w.send(a, "two", team.Direct)
	quiet(t, "steered into a turn with the old choice", x.Steers)
	x.Finish("done")
	y := receive(t, w.turns)
	if y.Config.ID != x.Config.ID || y.Config.Settings.Reasoning != provider.ReasoningHigh {
		t.Fatal(y.Config)
	}
	y.Finish("done")
	w.settled(a)
	log := w.transcript(a)
	if log[0].Choice.Reasoning != "" || log[2].Choice.Reasoning != provider.ReasoningHigh {
		t.Fatal(log)
	}
}

// A failure is tried again after a delay that grows and survives a restart. A
// message does not shorten it, but a person can.
func TestFailureDelay(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.busy.Store(3)
	w.start()
	w.send(a, "one", team.Direct)
	first := w.wait(a, "delayed", func(st Status) bool { return st.Waiting == Failure }).Until
	if wait := time.Until(first); wait < time.Second || wait > 2*time.Second {
		t.Fatal(wait)
	}
	w.restart()
	w.send(a, "two", team.Direct)
	if st := w.status(a); st.Waiting != Failure || !st.Until.Equal(first) || !st.NextCheck.Equal(first) || st.WaitReason != "" || st.Problem != "" {
		t.Fatal(st)
	}
	w.busy.Store(3)
	w.resume(a)
	second := w.wait(a, "delayed again", func(st Status) bool { return st.Waiting == Failure }).Until
	// The resume forgot the first attempt, so this is the first again.
	if wait := time.Until(second); wait > 2*time.Second {
		t.Fatal(wait)
	}
	receive(t, w.turns).Finish("done")
	w.settled(a)
}

func TestBackoff(t *testing.T) {
	var got []time.Duration
	for _, n := range []int{0, 1, 5, 9, 1000} {
		got = append(got, backoff(failureDelay, n))
	}
	equal(t, "delays", got, 2*time.Second, 4*time.Second, 64*time.Second, 15*time.Minute, 15*time.Minute)
}

// Unsent means that the message certainly never left. It goes into the next turn,
// because this one takes no more. Rejected means the same for this message only.
func TestSteerNotTaken(t *testing.T) {
	for _, state := range []provider.SteerState{provider.SteerUnsent, provider.SteerRejected} {
		t.Run(string(state), func(t *testing.T) {
			w := newWorld(t, nil)
			a := w.member()
			w.start()
			w.send(a, "one", team.Direct)
			x := receive(t, w.turns)
			w.unsteady.Store(&provider.SteerReceipt{State: state})
			w.send(a, "two", team.Direct)
			w.wait(a, "refused", func(Status) bool { return w.unsteady.Load() == nil })
			w.send(a, "three", team.Direct)
			if state == provider.SteerRejected {
				x.Record(receive(t, x.Steers))
			} else {
				quiet(t, "steered into a closed turn", x.Steers)
			}
			x.Finish("done")
			y := receive(t, w.turns)
			if !strings.Contains(y.Request.Input, "input two") || strings.Contains(y.Request.Input, "input three") != (state == provider.SteerUnsent) {
				t.Fatal(y.Request.Input)
			}
			y.Finish("done")
			w.settled(a)
		})
	}
}

// Nobody knows whether an uncertain steer arrived. The turn is cancelled, and what
// the provider has decides.
func TestSteerUncertain(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.send(a, "one", team.Direct)
	x := receive(t, w.turns)
	w.unsteady.Store(&provider.SteerReceipt{State: provider.SteerUncertain})
	w.send(a, "two", team.Direct)
	receive(t, x.Done())
	w.wait(a, "delayed", func(st Status) bool { return st.Waiting == Failure && st.Inputs == 2 })
	w.resume(a)
	receive(t, w.turns).Finish("done")
	w.settled(a)
	if log := w.transcript(a); slices.ContainsFunc(log, func(e Entry) bool { return e.Outcome == "uncertain" }) {
		t.Fatal(log)
	}
}

// The cancel comes when the provider has already committed. The commit counts.
func TestCommitBeatsCancel(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.send(a, "one", team.Direct)
	x := receive(t, w.turns)
	reached, release := faulttest.Block(t, "loop/run/returned")
	x.Finish("done")
	receive(t, reached)
	w.pause(a)
	release()
	w.wait(a, "stopped", func(st Status) bool { return st.Phase == "" })
	if log := w.transcript(a); len(log) != 2 || log[1].Outcome != "committed" {
		t.Fatal(log)
	}
	equal(t, "states", states(w.inputs(a)), Delivered)
}

// A provider that asks for a tool without a stored call, or twice, is broken. It may
// repeat an event if the answer was lost. That does not allow the call again.
func TestToolNeedsStoredCall(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	w := newWorld(t, nil)
	w.loop.tools = w.tools
	a := w.member()
	w.send(a, "one", team.Direct)
	x, _, err := w.begin(a, "run")
	check(t, err)
	d := newDriver(w.loop, &slot{wake: make(chan struct{}, 1)}, x, w.choice(), nil)
	c := provider.ToolCall{ID: "c", Name: "test", Arguments: json.RawMessage("{}")}
	event := func(sequence uint64, item provider.Item) error {
		return d.event(ctx, provider.Event{RunID: "run", Sequence: sequence, Item: item})
	}
	_, err = d.tool(ctx, c)
	want(t, err, provider.ErrProtocol)
	want(t, d.event(ctx, provider.Event{RunID: "other", Sequence: 1, Item: c}), ErrConflict)
	check(t, event(1, c))
	check(t, event(1, c))
	go func() { close((<-w.tools.(gates)).done) }()
	result, err := d.tool(ctx, c)
	check(t, err)
	refused := func(when string) {
		t.Helper()
		if _, err := d.tool(ctx, c); !errors.Is(err, provider.ErrProtocol) {
			t.Fatal("the tool ran again", when, err)
		}
	}
	refused("without an event")
	check(t, event(1, c))
	refused("after the event was repeated")
	want(t, event(2, c), ErrConflict)
	refused("after its ID was used again")
	check(t, event(2, provider.ToolFinished{CallID: "c", Result: result}))
	check(t, event(1, c))
	refused("after its result")
	want(t, event(3, c), ErrConflict)
	refused("after its result, with its ID used again")
	if n := len(w.transcript(a)); n != 3 {
		t.Fatal("stored", n)
	}
}

// The answer to a recorded steer was lost, and the next one is on its way when the
// provider repeats the event.
func TestRepeatedSteerEvent(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.send(a, "one", team.Direct)
	x, _, err := w.begin(a, "run")
	check(t, err)
	d := newDriver(w.loop, &slot{wake: make(chan struct{}, 1)}, x, w.choice(), nil)
	steer := func(key string) provider.SteerMessage {
		t.Helper()
		w.send(a, key, team.Direct)
		b, err := w.steer(x, "attempt")
		check(t, err)
		d.steered = b
		return provider.SteerMessage{MessageID: key, Text: b.text}
	}
	event := func(sequence uint64, item provider.Item) {
		t.Helper()
		check(t, d.event(t.Context(), provider.Event{RunID: "run", Sequence: sequence, Item: item}))
	}
	two := steer("two")
	event(1, two)
	three := steer("three")
	event(1, two)
	event(2, three)
}

// A direct input arrives between the look at the queue and the steer. Whether the
// tools must stop waiting depends on what was sent, not on an earlier look.
func TestDirectJoinsNotice(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.send(a, "start", team.Direct)
	x := receive(t, w.turns)
	asked, answer := make(chan struct{}), make(chan struct{})
	w.asked.Store(&question{asked, answer})
	w.send(a, "notice", team.Notice)
	receive(t, asked)
	w.send(a, "direct", team.Direct)
	close(answer)
	first := receive(t, x.Steers)
	receive(t, called(t, w, x, "one").release)
	x.Record(first)
	if first.MessageID != "notice" {
		t.Fatal(first)
	}
	if !strings.Contains(first.Text, "input direct") {
		x.Record(receive(t, x.Steers))
	}
	x.Finish("done")
	w.settled(a)
}

// The direct input does not fit into the next message. Until it is its turn, the
// notices before it are still only notices, and wait for the tool.
func TestDirectBehindFullBatch(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.send(a, "start", team.Direct)
	x := receive(t, w.turns)
	tool := called(t, w, x, "one")
	full := message("full", team.Notice)
	for range maxImages {
		full.Images = append(full.Images, provider.Image{MIMEType: "image/png", Data: []byte("x")})
	}
	direct := message("direct", team.Direct)
	direct.Images = full.Images[:1]
	w.write(func(tx *store.Tx) error {
		return errors.Join(w.loop.Enqueue(tx, a.Agent, full), w.loop.Enqueue(tx, a.Agent, direct))
	})
	quiet(t, "notices interrupted a tool", x.Steers)
	quiet(t, "notices released a tool", tool.release)
	close(tool.done)
	x.Record(receive(t, x.Steers))
	x.Record(receive(t, x.Steers))
	x.Finish("done")
	w.settled(a)
}

// Stored images that are not the ones that arrived are never sent. They do not
// disturb a running turn, and a fresh one says what is wrong.
func TestDamagedImages(t *testing.T) {
	for what, damage := range map[string]string{
		"other bytes": `[{"MIMEType":"image/png","Data":"eA=="}]`,
		"no image":    `[]`,
		"nonsense":    `nonsense`,
	} {
		t.Run(what, func(t *testing.T) {
			w := newWorld(t, nil)
			a := w.member()
			w.start()
			w.send(a, "start", team.Direct)
			x := receive(t, w.turns)
			bad := message("bad", team.Direct)
			bad.Images = []provider.Image{{MIMEType: "image/png", Data: []byte("good")}}
			w.write(func(tx *store.Tx) error {
				if err := w.loop.Enqueue(tx, a.Agent, message("before", team.Direct)); err != nil {
					return err
				}
				if err := w.loop.Enqueue(tx, a.Agent, bad); err != nil {
					return err
				}
				_, err := tx.Exec(`UPDATE inputs SET images=? WHERE key='bad'`, []byte(damage))
				return err
			})
			before := receive(t, x.Steers)
			if strings.Contains(before.Text, "input bad") || len(before.Images) != 0 {
				t.Fatal(before)
			}
			x.Record(before)
			quiet(t, "sent damaged images", x.Steers)
			quiet(t, "damaged images ended a turn", x.Done())
			x.Finish("done")
			w.stopped(a, ImagesUnavailable)
			quiet(t, "started a turn with damaged images", w.turns)
			equal(t, "states", states(w.inputs(a)), Delivered, Delivered, Waiting)
		})
	}
}

// A member works while a turn runs. A crash ends the work, and recovery is none.
func TestWork(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	journal := func(want ...events.Type) {
		t.Helper()
		var got []events.Type
		w.read(func(tx *store.Tx) error {
			all, err := events.New().Journal(tx, a.Project, 0, 100)
			for _, e := range all {
				if e.Member == a.Member && e.Type != events.MemberCreated {
					got = append(got, e.Type)
				}
			}
			return err
		})
		equal(t, "journal", got, want...)
	}
	w.start()
	w.send(a, "one", team.Direct)
	receive(t, w.turns)
	journal(events.MemberWorking)
	w.pause(a)
	w.wait(a, "stopped", func(st Status) bool { return st.Phase == "" })
	journal(events.MemberWorking, events.MemberIdle)
	w.resume(a)
	receive(t, w.turns).Say("hello")
	w.kill()
	w.open()
	w.pause(a)
	w.start()
	w.wait(a, "recovered", func(st Status) bool { return st.Run == "" })
	journal(events.MemberWorking, events.MemberIdle, events.MemberWorking, events.MemberIdle)
}

// The choice changes after the session was opened, but before the turn is stored.
// Nothing is sent with the old one.
func TestChoiceDuringPreparation(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	reached, release := faulttest.Block(t, "loop/prepare/after-create")
	w.start()
	w.send(a, "one", team.Direct)
	receive(t, reached)
	w.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agents SET reasoning='high', revision=revision+1 WHERE id=?`, a.Agent)
		return err
	})
	release()
	x := receive(t, w.turns)
	if x.Config.Settings.Reasoning != provider.ReasoningHigh {
		t.Fatal(x.Config)
	}
	x.Finish("done")
	w.settled(a)
	if log := w.transcript(a); len(log) != 2 {
		t.Fatal(log)
	}
}

// The provider has a turn in the conversation that Core knows nothing about. Core
// does not continue from there.
func TestUnknownCheckpoint(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.send(a, "one", team.Direct)
	x := receive(t, w.turns)
	x.Finish("done")
	w.settled(a)
	session, err := w.model.OpenSession(t.Context(), x.Config.ID)
	check(t, err)
	go func() { (<-w.turns).Finish("unknown") }()
	_, err = session.Run(t.Context(), provider.RunRequest{RunID: "other", Input: "hello"}, provider.Handlers{})
	check(t, err)
	w.send(a, "two", team.Direct)
	w.stopped(a, ReconciliationRequired)
	quiet(t, "continued from an unknown turn", w.turns)
	equal(t, "states", states(w.inputs(a)), Delivered, Waiting)
}
