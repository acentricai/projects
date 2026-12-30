package loop

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// interrupted is the session of a turn that ended without a commit, as a provider
// may report it.
type interrupted struct {
	status        provider.SessionStatus
	missing       bool // The provider knows nothing about the session.
	report        provider.RecoveryReport
	lose          bool // The provider does what it is asked, but the answer is lost.
	adopted, back int
}

func (s *interrupted) Config(context.Context) (provider.SessionConfig, error) {
	return provider.SessionConfig{ID: "session", Model: scripted.Model}, nil
}

func (s *interrupted) Status(context.Context) (provider.SessionStatus, error) {
	if s.missing {
		return provider.SessionStatus{}, provider.ErrSessionNotFound
	}
	return s.status, nil
}

func (s *interrupted) InspectRecovery(context.Context) (provider.RecoveryReport, error) {
	return s.report, nil
}

func (s *interrupted) answer() error {
	s.status.State, s.status.Interrupted = provider.SessionIdle, nil
	if s.lose {
		return provider.ErrWorkerLost
	}
	return nil
}

func (s *interrupted) Adopt(_ context.Context, a provider.Adoption) (provider.Result, error) {
	if a.EvidenceID != "reviewed" || !a.Reconciled || a.RunID != "cut" {
		return provider.Result{}, provider.ErrCannotAdopt
	}
	s.adopted++
	s.status.LastCommitted = &provider.RunCheckpoint{RunID: a.RunID, FinalSequence: a.FinalSequence, Adopted: true, Steers: s.report.Steers}
	return provider.Result{}, s.answer()
}

func (s *interrupted) Rollback(context.Context) error {
	s.back++
	return s.answer()
}

// cut returns a turn that was sent and whose outcome Core does not know. The
// provider has a complete answer.
func cut(t *testing.T) (*world, turn, *interrupted) {
	t.Helper()
	w := newWorld(t, nil)
	w.loop.tools = w.tools
	a := w.member()
	w.send(a, "original", team.Direct)
	x, b, err := w.begin(a, "cut")
	check(t, err)
	w.write(func(tx *store.Tx) error { return w.loop.uncertain(tx, x) })
	return w, x, &interrupted{
		status: provider.SessionStatus{SessionID: "session", State: provider.SessionRecoveryRequired, Interrupted: &provider.InterruptedRun{RunID: "cut"}},
		report: provider.RecoveryReport{RunID: "cut", NativeState: provider.NativeRunCompleted, CanAdopt: true, CanRollback: true, EvidenceID: "reviewed",
			Items: []provider.Item{provider.UserMessage{Text: b.text}, said("saved answer")}},
	}
}

func (w *world) outcome(x turn) (state string) {
	w.t.Helper()
	w.read(func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT state FROM turns WHERE run=?`, x.run).Scan(&state)
	})
	return state
}

func TestRecoveryAdoption(t *testing.T) {
	for _, lose := range []bool{false, true} {
		w, x, s := cut(t)
		s.lose = lose
		if lose {
			want(t, w.loop.reconcile(t.Context(), x, s), provider.ErrWorkerLost)
			if got := w.outcome(x); got != "uncertain" {
				t.Fatal(got)
			}
		}
		check(t, w.loop.reconcile(t.Context(), x, s))
		log := w.transcript(x.Subject)
		if len(log) != 2 || log[1].Outcome != "adopted" || log[1].Event.Item != said("saved answer") || s.adopted != 1 || s.back != 0 {
			t.Fatal(log, s)
		}
		equal(t, "states", states(w.inputs(x.Subject)), Delivered)
	}
}

// Core stopped before it sent a steer, and then the model finished. The turn is adopted
// if the provider knows nothing of the steer. If it may have been sent, the turn is
// rolled back, and the agent hears of it.
func TestRecoveryUnsentSteer(t *testing.T) {
	for _, sent := range []bool{false, true} {
		w, x, s := cut(t)
		w.write(func(tx *store.Tx) error { _, err := tx.Exec(`UPDATE turns SET state='active'`); return err })
		w.send(x.Subject, "late", team.Direct)
		_, err := w.steer(x, "attempt")
		check(t, err)
		w.write(func(tx *store.Tx) error { return w.loop.uncertain(tx, x) })
		outcome, left := "adopted", []State{Delivered, Waiting}
		if sent {
			s.report.Steers = []provider.SteerReceipt{{MessageID: "late", AttemptID: "attempt", State: provider.SteerUncertain}}
			s.report.CanAdopt = false // As package recovery decides.
			outcome, left = "rolled_back", []State{Waiting, Waiting}
		}
		check(t, w.loop.reconcile(t.Context(), x, s))
		if got := w.outcome(x); got != outcome {
			t.Fatal(got)
		}
		equal(t, "states", states(w.inputs(x.Subject)), left...)
	}
}

// With no safe rollback point, a mismatch leaves the turn for a person.
func TestRecoveryConflict(t *testing.T) {
	for what, change := range map[string]func(*interrupted){
		"another run": func(s *interrupted) { s.status.Interrupted.RunID = "different" },
		"a commit without its answer here": func(s *interrupted) {
			s.status = provider.SessionStatus{SessionID: "session", State: provider.SessionIdle, LastCommitted: &provider.RunCheckpoint{RunID: "cut", FinalSequence: 1}}
		},
		"another session":     func(s *interrupted) { s.status.SessionID = "other" },
		"a partial report":    func(s *interrupted) { s.report.ItemsPartial = true },
		"another prompt":      func(s *interrupted) { s.report.Items[0] = provider.UserMessage{Text: "unrelated"} },
		"an unknown tool":     func(s *interrupted) { s.report.Items[1] = provider.ToolCall{ID: "other", Name: "bash"} },
		"an unsaved message":  func(s *interrupted) { s.report.Items = append(s.report.Items, said("more")) },
		"no answer":           func(s *interrupted) { s.report.Items = s.report.Items[:1] },
		"nothing is possible": func(s *interrupted) { s.report.CanAdopt, s.report.CanRollback = false, false },
		"a commit unknown here": func(s *interrupted) {
			s.status.LastCommitted = &provider.RunCheckpoint{RunID: "other"}
		},
		"an unknown steer": func(s *interrupted) {
			s.report.Steers = []provider.SteerReceipt{{MessageID: "other", AttemptID: "unknown", State: provider.SteerRecorded}}
		},
	} {
		t.Run(what, func(t *testing.T) {
			w, x, s := cut(t)
			s.report.CanRollback = false
			change(s)
			if err := w.loop.reconcile(t.Context(), x, s); err == nil || w.outcome(x) != "uncertain" || s.adopted != 0 || s.back != 0 {
				t.Fatal(err, w.outcome(x), s)
			}
			if log := w.transcript(x.Subject); len(log) != 1 {
				t.Fatal("stored an unverified answer", log)
			}
		})
	}
}

// The provider rolled back, but the answer was lost. The second look finds the
// intention and does not ask again.
func TestRollbackGap(t *testing.T) {
	w, x, s := cut(t)
	s.report.CanAdopt, s.lose = false, true
	call := provider.ToolCall{ID: "notify", Name: "test", Arguments: json.RawMessage("{}")}
	w.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE turns SET state='active'`)
		return errors.Join(err, record(tx, x.Agent, provider.Event{RunID: "cut", Sequence: 1, Item: call}, batch{}), w.loop.uncertain(tx, x))
	})
	w.loop.tools = witness{newGates()}
	want(t, w.loop.reconcile(t.Context(), x, s), provider.ErrWorkerLost)
	check(t, w.loop.reconcile(t.Context(), x, s))
	if s.back != 1 {
		t.Fatal("rolled back twice")
	}
	_, b, err := w.begin(x.Subject, "second")
	check(t, err)
	if !strings.Contains(b.text, "seen by a witness") {
		t.Fatal("the model does not learn what was found", b.text)
	}
}

// After a compaction inside the turn a provider may know where to go back to, but
// not how the turn ended. That is enough to roll back and to send the input again.
func TestRollbackWithoutOutcome(t *testing.T) {
	w, x, s := cut(t)
	s.report = provider.RecoveryReport{RunID: "cut", NativeState: provider.NativeRunUnknown, ItemsPartial: true, CanRollback: true}
	check(t, w.loop.reconcile(t.Context(), x, s))
	if got := w.outcome(x); got != "rolled_back" || s.back != 1 || s.adopted != 0 {
		t.Fatal(got, s)
	}
	_, b, err := w.begin(x.Subject, "second")
	check(t, err)
	if !strings.Contains(b.text, "original") {
		t.Fatal("the input was lost", b.text)
	}
}

type witness struct{ gates }

func (witness) Evidence(context.Context, Attempt, provider.ToolCall) (Evidence, error) {
	return "seen by a witness", nil
}

// The provider is where it was before the turn. A turn that was only stored was
// never sent. One with events must have an explanation.
func TestRecoveryIdle(t *testing.T) {
	for _, missing := range []bool{false, true} {
		w, x, s := cut(t)
		s.status = provider.SessionStatus{SessionID: "session", State: provider.SessionIdle}
		s.missing = missing
		check(t, w.loop.reconcile(t.Context(), x, s))
		if got := w.outcome(x); got != "rolled_back" || s.back != 0 {
			t.Fatal(got)
		}
		equal(t, "states", states(w.inputs(x.Subject)), Waiting)

		w, x, s = cut(t)
		s.status = provider.SessionStatus{SessionID: "session", State: provider.SessionIdle}
		s.missing = missing
		w.write(func(tx *store.Tx) error {
			return insertEvent(tx, x.Agent, provider.Event{RunID: "cut", Sequence: 1, Item: said("hello")}, batch{})
		})
		want(t, w.loop.reconcile(t.Context(), x, s), ErrConflict)
	}
}

// What nobody can explain stops the agent and is shown. A look on request is
// possible, and does not repeat the turn.
func TestUnexplained(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.send(a, "one", team.Direct)
	x := receive(t, w.turns)
	x.Say("working")
	w.kill()
	w.open()
	// Somebody has replaced the transcript.
	w.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE turns SET session='another'`)
		return err
	})
	w.start()
	w.stopped(a, ReconciliationRequired)
	w.send(a, "two", team.Direct)
	w.resume(a)
	w.stopped(a, ReconciliationRequired)
	quiet(t, "an unexplained turn was repeated", w.turns)
	if st := w.status(a); st.Run == "" || st.Inputs != 1 {
		t.Fatal(st)
	}
	equal(t, "states", states(w.inputs(a)), Uncertain, Waiting)
}
