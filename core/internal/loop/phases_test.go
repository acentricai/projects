package loop

import (
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// told reads the status of a member at every hint, as a screen does, until it is right.
func (w *world) told(h *events.Hints, a team.Subject, what string, ok func(Status) bool) {
	w.t.Helper()
	for deadline := time.After(10 * time.Second); ; {
		select {
		case <-h.New:
		case <-deadline:
			w.t.Fatalf("nobody heard that the agent is %s: %+v", what, w.status(a))
		}
		for _, c := range h.Take() {
			if c.Kind != events.Member || c.ID != string(a.Member) {
				w.t.Fatal("a hint about something else", c)
			}
		}
		if ok(w.status(a)) {
			return
		}
	}
}

func (w *world) head() (n int64) {
	w.t.Helper()
	w.read(func(tx *store.Tx) (err error) { n, err = w.loop.log.Head(tx); return err })
	return n
}

// Screens hear of every phase that lasts, without a write to the database. They also
// hear when the agent is free again, which is after the last change that is stored.
func TestPhasesAreAnnounced(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	h := w.loop.log.Hints()
	defer h.Close()
	w.start()
	// Screens show no phase of a subagent.
	b := w.helper(a)
	w.finish(b, w.ask(b, "two"), "done")
	w.wait(b, "free", func(st Status) bool { return st.Phase == "" })
	quiet(t, "a hint about a subagent", h.New)

	x := w.ask(a, "one")
	w.told(h, a, "thinking", func(st Status) bool { return st.Phase == Inference })
	head := w.head()
	tool := called(t, w, x, "tool")
	w.told(h, a, "using a tool", func(st Status) bool { return st.Phase == ToolsRunning })
	close(tool.done)
	w.told(h, a, "thinking again", func(st Status) bool { return st.Phase == Inference })
	if now := w.head(); now != head {
		t.Error("a phase was stored", head, now)
	}
	reached, release := faulttest.Block(t, "loop/settle/after-commit")
	x.Finish("done")
	receive(t, reached)
	w.told(h, a, "settling", func(st Status) bool { return st.Phase == Settling })
	release()
	w.told(h, a, "free", func(st Status) bool { return st.Phase == "" && st.Run == "" })
}

func TestRecoveryIsAnnounced(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.ask(a, "one")
	w.kill()
	w.open()
	reached, release := faulttest.Block(t, "loop/undo/after-intent")
	if st := w.status(a); !st.Recovering.IsZero() {
		t.Fatal("nobody looks at the turn yet", st)
	}
	h := w.loop.log.Hints()
	defer h.Close()
	w.start()
	receive(t, reached)
	w.told(h, a, "recovering", func(st Status) bool { return !st.Recovering.IsZero() && st.Phase == "" && st.Activity == Idle })
	release()
	w.told(h, a, "working again", func(st Status) bool { return st.Recovering.IsZero() && st.Phase == Inference })
}
