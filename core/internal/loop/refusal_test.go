package loop

import (
	"fmt"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// A bad middle arrival cannot discard good neighbors, even when the
// original provider refusal did not identify which input was invalid.
func TestIsolateInvalidInput(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.pause(w.manager)
	w.send(a, "first", team.Direct)
	bad := Input{Key: "bad", Ref: "m42", Kind: KindMessage, From: "manager", Delivery: team.Direct, Text: "withheld text"}
	w.write(func(tx *store.Tx) error { return w.loop.Enqueue(tx, a.Agent, bad) })
	w.send(a, "last", team.Direct)
	w.fail(provider.ErrInvalidInput)
	w.start()
	first := receive(t, w.turns)
	contains(t, "first", first.Request.Input, true, "input first")
	contains(t, "first", first.Request.Input, false, bad.Text, "input last")
	receive(t, called(t, w, first, "tool").release)
	w.fail(fmt.Errorf("private diagnostic: %w", provider.ErrInvalidInput))
	first.Finish("ok")
	notice := receive(t, w.turns)
	contains(t, "recipient notice", notice.Request.Input, true, "m42", "manager", "not delivered", "invalid")
	contains(t, "recipient notice", notice.Request.Input, false, bad.Text, "private diagnostic", "input last")
	notice.Finish("noted")
	last := receive(t, w.turns)
	contains(t, "last", last.Request.Input, true, "input last")
	w.finish(a, last, "done")
	w.write(func(tx *store.Tx) error { return w.loop.Enqueue(tx, a.Agent, bad) }) // original is immutable
	inputs := w.inputs(a)
	equal(t, "states", states(inputs), Delivered, Delivered, Delivered)
	if inputs[1].Text != bad.Text || inputs[1].retry != "notice" {
		t.Fatal("lost the original input")
	}
	sender := w.inputs(w.manager)
	if !w.status(w.manager).Paused || len(sender) != 1 || sender[0].Delivery != team.Notice || sender[0].Kind != KindSystem {
		t.Fatal("sender not notified exactly once while paused")
	}
	contains(t, "sender notice", sender[0].Text, true, "m42", "not delivered", string(a.Member))
	contains(t, "sender notice", sender[0].Text, false, bad.Text, "private diagnostic")
}

// No active turn exists if a provider refuses a prompt when preparing a
// handoff. Exercise the real validation of a malformed image here.
func TestInvalidInputInHandoff(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	first := w.ask(a, "one")
	w.finish(a, first, "first answer")
	w.move(a, w.second)
	bad := Input{Key: "bad", Ref: "m7", Kind: KindMessage, From: "human", Delivery: team.Direct, Text: "withheld", Images: []Image{{MIMEType: "image/png", Data: []byte("invalid")}}}
	w.write(func(tx *store.Tx) error { return w.loop.Enqueue(tx, a.Agent, bad) })
	next := receive(t, w.turns)
	if len(next.Request.Images) != 0 || next.Request.Handoff == nil {
		t.Fatal("notice retained the bad image or lost history")
	}
	contains(t, "notice", next.Request.Input, true, "m7", "Tell the human", "images")
	contains(t, "notice", next.Request.Input, false, bad.Text)
	next.Finish("done")
	reminder := receive(t, w.turns) // The human still has to hear of it.
	contains(t, "reminder", reminder.Request.Input, true, "since m7 reached you")
	w.finish(a, reminder, "done")
}

func TestRefusalSurvivesRestart(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	bad := Input{Key: "output", Kind: KindBash, Delivery: team.Notice, Text: "raw data", Bash: &Bash{Ref: "b1"}}
	w.write(func(tx *store.Tx) error { return w.loop.Enqueue(tx, a.Agent, bad) })
	w.loop.tools = w.tools
	w.fail(provider.ErrInvalidInput)
	check(t, w.loop.execute(t.Context(), a.Agent, &slot{wake: make(chan struct{}, 1)}))
	w.restart()
	notice := receive(t, w.turns)
	contains(t, "notice after crash", notice.Request.Input, true, "command b1", "invalid")
	contains(t, "notice after crash", notice.Request.Input, false, bad.Text)
	w.finish(a, notice, "done")
}

func TestRefusalStopsOnlyBroaderFailures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		failures []error
	}{
		{"configuration", []error{provider.ErrInvalidRequest}},
		{"notice", []error{provider.ErrInvalidInput, provider.ErrInvalidInput}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t, nil)
			a := w.member()
			w.loop.tools = w.tools
			w.send(a, "one", team.Direct)
			for _, err := range tc.failures {
				w.fail(err)
				check(t, w.loop.execute(t.Context(), a.Agent, &slot{wake: make(chan struct{}, 1)}))
			}
			if w.status(a).Problem != ProviderUnavailable {
				t.Fatal("would loop on a provider failure")
			}
			w.start()
			w.resume(a)
			next := receive(t, w.turns)
			if strings.Contains(next.Request.Input, "input one") != (tc.name == "configuration") {
				t.Fatal("configuration and invalid input confused")
			}
			w.finish(a, next, "ok")
		})
	}
}
