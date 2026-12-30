package loop

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func said(text string) provider.AssistantMessage { return provider.AssistantMessage{Text: text} }

func TestInputOrderingAndWake(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	ready := func(want bool) {
		t.Helper()
		f, err := w.loop.scan(t.Context())
		check(t, err)
		if len(f.ready) > 0 != want {
			t.Fatal(f.ready)
		}
	}
	w.pause(a)
	receive(t, w.loop.changed)
	w.send(a, "i1", team.Notice)
	ready(false)
	_, _, err := w.begin(a, "run")
	want(t, err, errChanged)

	w.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TRIGGER fail BEFORE UPDATE ON loops BEGIN SELECT raise(ABORT, 'failure'); END`)
		return err
	})
	direct := message("i2", team.Direct)
	enqueue := func(in Input) error {
		return w.db.Write(t.Context(), func(tx *store.Tx) error { return w.loop.Enqueue(tx, a.Agent, in) })
	}
	if enqueue(direct) == nil || w.status(a).Activity != Paused || len(w.inputs(a)) != 1 {
		t.Fatal("stored a part of an input")
	}
	w.write(func(tx *store.Tx) error { _, err := tx.Exec(`DROP TRIGGER fail`); return err })
	check(t, enqueue(direct))
	receive(t, w.loop.changed)
	ready(true)
	if w.status(a).Activity == Paused {
		t.Fatal("a direct input did not end the pause")
	}
	w.pause(a)
	check(t, enqueue(direct))
	if w.status(a).Activity != Paused || len(w.inputs(a)) != 2 {
		t.Fatal("the same input counted twice")
	}
	direct.Text = "changed"
	want(t, enqueue(direct), problem.Conflict)
	w.resume(a)
	receive(t, w.loop.changed)
	ready(true)
	w.read(func(tx *store.Tx) error {
		all, err := w.loop.Inputs(tx, a.Agent, w.inputs(a)[0].Arrival, 1)
		if len(all) != 1 || all[0].Key != "i2" {
			t.Fatal(all)
		}
		return err
	})
}

func TestTranscript(t *testing.T) {
	w := newWorld(t, nil)
	a, other := w.member(), w.member()
	images := []provider.Image{{MIMEType: "image/png", Data: []byte("image")}}
	first := message("first", team.Direct)
	first.Attachments, first.Images = []string{"~/a.png"}, images
	w.write(func(tx *store.Tx) error { return w.loop.Enqueue(tx, a.Agent, first) })
	turn, b, err := w.begin(a, "run-1")
	check(t, err)
	if b.digest != provider.DigestImages(images) || !strings.Contains(b.text, "input first") {
		t.Fatal(b)
	}
	items := []provider.Item{
		provider.UserMessage{Text: b.text, ImageDigest: b.digest},
		provider.ToolCall{ID: "a", Name: "bash", Arguments: json.RawMessage(`{"command":"ls"}`)},
		provider.ToolFinished{CallID: "a", Result: provider.ToolResult{Text: "result"}},
		nil, // The steer.
		said("interim"),
		said("final"),
	}
	want(t, w.record(turn, 2, items[2], batch{}), ErrConflict) // A gap.
	check(t, w.record(turn, 1, items[1], batch{}))
	boundary := w.transcript(a)[1].Position

	w.send(a, "two", team.Direct)
	steered, err := w.steer(turn, "attempt")
	check(t, err)
	items[3] = provider.SteerMessage{MessageID: "two", Text: steered.text}
	w.send(a, "three", team.Direct)
	_, err = w.steer(turn, "attempt")
	want(t, err, ErrConflict) // One at a time.
	accepted := provider.SteerReceipt{MessageID: "two", AttemptID: "attempt", State: provider.SteerAccepted}
	want(t, w.db.Write(t.Context(), func(tx *store.Tx) error { return reject(tx, turn.run, accepted) }), ErrConflict)
	equal(t, "states", states(w.inputs(a)), Sending, Sending, Waiting)
	check(t, w.record(turn, 2, items[2], batch{}))
	want(t, w.record(turn, 3, provider.SteerMessage{MessageID: "two", Text: "wrong"}, steered), ErrConflict)
	for i, item := range items[3:] {
		check(t, w.record(turn, uint64(i+3), item, steered))
		check(t, w.record(turn, uint64(i+3), item, steered)) // The answer was lost.
	}
	want(t, w.record(turn, 5, said("different"), batch{}), ErrConflict)
	equal(t, "states", states(w.inputs(a)), Sending, Recorded, Waiting)

	// Core stops after the last event, before the turn is settled.
	w.kill()
	w.open()
	equal(t, "states", states(w.inputs(a)), Uncertain, Uncertain, Waiting)
	_, _, err = w.begin(a, "run-2")
	want(t, err, ErrUnsettled)
	recorded := accepted
	recorded.State = provider.SteerRecorded
	c := provider.RunCheckpoint{FinalSequence: 2, Steers: []provider.SteerReceipt{recorded}}
	want(t, w.commit(turn, c), ErrConflict) // It ends with a tool.
	c.FinalSequence = 4
	want(t, w.commit(turn, c), ErrUnsettled) // An interim answer is not the final one.
	c.FinalSequence = 5
	wrong := turn
	wrong.session = "wrong"
	want(t, w.commit(wrong, c), ErrConflict)
	check(t, w.commit(turn, c))
	check(t, w.commit(turn, c))
	equal(t, "states", states(w.inputs(a)), Delivered, Delivered, Waiting)

	log := w.transcript(a)
	for i, e := range log {
		if !reflect.DeepEqual(e.Event, provider.Event{RunID: "run-1", Sequence: uint64(i), Item: items[i]}) || e.Outcome != "committed" || e.Final != 5 {
			t.Fatal(i, e)
		}
	}
	if len(log) != len(items) || log[0].Origins[0].Attachments[0] != "~/a.png" || log[0].Provider != "scripted" || log[0].Choice != w.choice() {
		t.Fatal(log[0])
	}
	w.read(func(tx *store.Tx) error {
		some, err := w.loop.Transcript(tx, a.Agent, Window{After: boundary, Through: w.inputs(a)[1].Position}, 10)
		if len(some) != 2 || some[0].Event.Kind() != provider.KindToolFinished || some[1].Origins[0].Key != "two" || time.Since(some[1].At) > time.Minute {
			t.Fatal(some)
		}
		tools, e := w.loop.Transcript(tx, a.Agent, Window{Kind: provider.KindToolCall}, 10)
		if len(tools) != 1 {
			t.Fatal(tools)
		}
		return errors.Join(err, e)
	})
	if len(w.transcript(other)) != 0 {
		t.Fatal("one agent sees the transcript of another")
	}
}

// A provider notes each steer before it sends it, and its checkpoint lists them all. So
// one that is only bound here was never sent, and waits for the next turn.
func TestUnsentSteers(t *testing.T) {
	recorded := func(key string) provider.SteerReceipt {
		return provider.SteerReceipt{AttemptID: "attempt", MessageID: key, State: provider.SteerRecorded}
	}
	refused := provider.SteerReceipt{AttemptID: "attempt", MessageID: "b", State: provider.SteerRejected}
	for _, c := range []struct {
		what   string
		took   bool // Whether the model took the first steer.
		steers []provider.SteerReceipt
		err    error
		states []State
		next   string
	}{
		{"one taken", true, []provider.SteerReceipt{recorded("b")}, nil, []State{Delivered, Delivered, Waiting, Waiting}, "c d"},
		{"one refused", false, []provider.SteerReceipt{refused}, nil, []State{Delivered, Waiting, Waiting, Waiting}, "b c d"},
		{"taken by another attempt", true, []provider.SteerReceipt{recorded("b"), {AttemptID: "other", MessageID: "c", State: provider.SteerRecorded}}, ErrUnsettled, nil, ""},
		{"not known", true, []provider.SteerReceipt{recorded("b"), {AttemptID: "attempt", MessageID: "c", State: provider.SteerUncertain}}, ErrUnsettled, nil, ""},
	} {
		t.Run(c.what, func(t *testing.T) {
			w := newWorld(t, nil)
			a := w.member()
			w.send(a, "a", team.Direct)
			x, _, err := w.begin(a, "run")
			check(t, err)
			w.send(a, "b", team.Direct)
			b, err := w.steer(x, "attempt")
			check(t, err)
			answer := uint64(1)
			if c.took {
				check(t, w.record(x, 1, provider.SteerMessage{MessageID: "b", Text: b.text}, b))
				answer++
			} else {
				w.write(func(tx *store.Tx) error { return reject(tx, x.run, refused) })
			}
			w.send(a, "c", team.Direct)
			w.send(a, "d", team.Direct)
			late, err := w.steer(x, "attempt")
			check(t, err)
			if len(late.keys) != 2 {
				t.Fatal("not one message", late.keys)
			}
			check(t, w.record(x, answer, said("answer"), batch{}))
			before := states(w.inputs(a))
			if err = w.commit(x, provider.RunCheckpoint{FinalSequence: answer, Steers: c.steers}); c.err != nil {
				want(t, err, c.err)
				equal(t, "states", states(w.inputs(a)), before...)
				return
			}
			check(t, err)
			equal(t, "states", states(w.inputs(a)), c.states...)
			y, n, err := w.begin(a, "next")
			check(t, err)
			equal(t, "the next turn", n.keys, strings.Fields(c.next)...)
			check(t, w.record(y, 1, said("answer"), batch{}))
			check(t, w.commit(y, provider.RunCheckpoint{FinalSequence: 1}))
			equal(t, "states", states(w.inputs(a)), Delivered, Delivered, Delivered, Delivered)
		})
	}
}

func TestReconciliation(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.send(a, "a", team.Direct)
	old, _, err := w.begin(a, "old")
	check(t, err)
	w.send(a, "b", team.Direct)
	_, err = w.steer(old, "attempt")
	check(t, err)
	check(t, w.record(old, 1, said("partial"), batch{}))
	// The model has seen the steer, but nobody here knows when.
	seen := provider.SteerReceipt{AttemptID: "attempt", MessageID: "b", State: provider.SteerRecorded}
	want(t, w.commit(old, provider.RunCheckpoint{FinalSequence: 1, Steers: []provider.SteerReceipt{seen}}), ErrUnsettled)
	_, _, err = w.begin(a, "new")
	want(t, err, ErrUnsettled)
	w.rollback(old)
	_, _, err = w.begin(a, "old")
	want(t, err, ErrConflict) // A run is never used twice.
	next, b, err := w.begin(a, "new")
	check(t, err)
	if len(b.keys) != 2 || !strings.Contains(b.text, "partial") {
		t.Fatal("the inputs or the progress of the interrupted turn are missing", b)
	}
	w.send(a, "c", team.Direct)
	_, err = w.steer(next, "new-attempt")
	check(t, err)
	check(t, w.record(next, 1, said("settled"), batch{}))
	refused := provider.SteerReceipt{AttemptID: "new-attempt", MessageID: "c", State: provider.SteerRejected}
	check(t, w.commit(next, provider.RunCheckpoint{FinalSequence: 1, Adopted: true, Steers: []provider.SteerReceipt{refused}}))
	equal(t, "states", states(w.inputs(a)), Delivered, Delivered, Waiting)
	log := w.transcript(a)
	if len(log) != 4 || log[1].Outcome != "rolled_back" || log[3].Outcome != "adopted" {
		t.Fatal(log)
	}
}

func TestConcurrentInput(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	var all sync.WaitGroup
	for range 12 {
		all.Go(func() {
			if err := w.db.Write(t.Context(), func(tx *store.Tx) error {
				return w.loop.Enqueue(tx, a.Agent, message("same", team.Direct))
			}); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	if n := len(w.inputs(a)); n != 1 {
		t.Fatal(n)
	}
}

func TestInvalidInput(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	many := make([]provider.Image, maxImages+1)
	for what, change := range map[string]func(*Input){
		"no key":             func(in *Input) { in.Key = "" },
		"no text":            func(in *Input) { in.Text = " " },
		"a zero byte":        func(in *Input) { in.Text = "a\x00" },
		"no kind":            func(in *Input) { in.Kind = "" },
		"no delivery":        func(in *Input) { in.Delivery = "" },
		"to a human":         func(in *Input) { in.Delivery = team.ToHuman },
		"unknown sender":     func(in *Input) { in.Kind = KindMessage },
		"no command":         func(in *Input) { in.Kind = KindBash },
		"too many images":    func(in *Input) { in.Images = many },
		"too large an image": func(in *Input) { in.Images = []provider.Image{{Data: make([]byte, maxImageBytes+1)}} },
	} {
		in := message("x", team.Direct)
		change(&in)
		err := w.db.Write(t.Context(), func(tx *store.Tx) error { return w.loop.Enqueue(tx, a.Agent, in) })
		if _, ok := problem.Of(err); !ok {
			t.Errorf("%s: %v", what, err)
		}
	}
	err := w.db.Write(t.Context(), func(tx *store.Tx) error {
		return w.loop.Enqueue(tx, id.New[id.Agent](), message("x", team.Direct))
	})
	want(t, err, problem.NotFound)
}

func TestSteeringRefusal(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.send(a, "a", team.Direct)
	turn, _, err := w.begin(a, "one")
	check(t, err)
	// Two inputs in one message are refused together.
	w.send(a, "b", team.Direct)
	w.send(a, "c", team.Direct)
	_, err = w.steer(turn, "attempt")
	check(t, err)
	b := provider.SteerReceipt{AttemptID: "attempt", MessageID: "b", State: provider.SteerRejected}
	w.write(func(tx *store.Tx) error { return reject(tx, turn.run, b) })
	equal(t, "states", states(w.inputs(a)), Sending, Rejected, Rejected)
	_, err = w.steer(turn, "attempt")
	want(t, err, errChanged) // They do not wait for this turn any more.
	w.send(a, "d", team.Direct)
	_, err = w.steer(turn, "unrelated")
	want(t, err, ErrConflict)
	_, err = w.steer(turn, "attempt")
	check(t, err)
	d := provider.SteerReceipt{AttemptID: "attempt", MessageID: "d", State: provider.SteerRejected}
	check(t, w.record(turn, 1, said("done"), batch{}))
	check(t, w.commit(turn, provider.RunCheckpoint{FinalSequence: 1, Steers: []provider.SteerReceipt{b, d}}))
	equal(t, "states", states(w.inputs(a)), Delivered, Waiting, Waiting, Waiting)
}

func TestNoticeImages(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	image := func(name string) provider.Image { return provider.Image{MIMEType: "image/png", Data: []byte(name)} }
	notice := func(key string, images ...provider.Image) {
		t.Helper()
		in := Input{Key: key, Kind: KindBash, Delivery: team.Notice, Text: "done " + key, Bash: &Bash{Ref: "b1"}, Attachments: []string{"image"}, Images: images, At: time.Unix(1, 0)}
		w.write(func(tx *store.Tx) error { return w.loop.Enqueue(tx, a.Agent, in) })
	}
	blocks := func(b batch, offset int) {
		t.Helper()
		all, err := b.layout.Split(b.text, b.images)
		check(t, err)
		if len(all) != offset+2 || offset > 0 && len(all[0].Images) != 0 {
			t.Fatal(all)
		}
		for i, name := range []string{"one", "two"} {
			x := all[offset+i]
			if len(x.Images) != 1 || string(x.Images[0].Data) != name || !strings.Contains(x.Text, "done "+name) || !strings.HasPrefix(x.Text, "<notices ") {
				t.Fatal("a notice lost its image", x)
			}
		}
	}
	notice("one", image("one"))
	notice("two", image("two"))
	notice("one", image("one"))
	w.kill()
	w.open()
	first, b, err := w.begin(a, "first")
	check(t, err)
	if len(b.keys) != 2 || b.digest != provider.DigestImages(b.images) {
		t.Fatal(b)
	}
	blocks(b, 0)
	w.rollback(first)

	// The same inputs again, now in the middle of a turn.
	w.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE inputs SET run='first' WHERE agent=?`, a.Agent)
		return err
	})
	w.send(a, "text", team.Direct)
	again, _, err := w.begin(a, "again")
	check(t, err)
	w.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE inputs SET run=NULL WHERE run='first'`)
		return err
	})
	b, err = w.steer(again, "attempt")
	check(t, err)
	blocks(b, 0)
	event := provider.SteerMessage{MessageID: "one", Text: b.text, ImageDigest: provider.DigestImages(b.images[:1])}
	want(t, w.record(again, 1, event, b), ErrConflict)
	event.ImageDigest = b.digest
	check(t, w.record(again, 1, event, b))
	check(t, w.record(again, 2, said("ok"), batch{}))
	receipt := provider.SteerReceipt{MessageID: "one", AttemptID: "attempt", State: provider.SteerRecorded}
	check(t, w.commit(again, provider.RunCheckpoint{FinalSequence: 2, Steers: []provider.SteerReceipt{receipt}}))
	w.read(func(tx *store.Tx) error {
		var kept int
		err := tx.QueryRow(`SELECT count(*) FROM inputs WHERE images IS NOT NULL`).Scan(&kept)
		if kept != 0 {
			t.Fatal("kept images that were delivered")
		}
		return err
	})

	full := make([]provider.Image, maxImages)
	for i := range full {
		full[i] = image("x")
	}
	notice("full", full...)
	notice("last", image("y"))
	w.read(func(tx *store.Tx) error {
		b, err := load(tx, a.Agent, true)
		if len(b.keys) != 1 || len(b.images) != maxImages {
			t.Fatal("more images than a provider takes in one message")
		}
		return err
	})
}
