package scripted

import (
	"context"
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
)

var _ provider.Provider = (*Provider)(nil)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type outcome struct {
	result provider.Result
	err    error
}

// start begins a run and returns the turn, the events so far and the outcome.
func start(t *testing.T, ctx context.Context, s provider.Session, turns chan *Turn, id string) (*Turn, *[]provider.EventKind, chan outcome) {
	t.Helper()
	kinds, out := new([]provider.EventKind), make(chan outcome, 1)
	go func() {
		r, err := s.Run(ctx, provider.RunRequest{RunID: id, Input: "hello"}, provider.Handlers{
			OnEvent: func(_ context.Context, e provider.Event) error {
				_, err := e.MarshalJSON()
				*kinds = append(*kinds, e.Kind())
				return err
			},
			OnToolCall: func(_ context.Context, c provider.ToolCall) (provider.ToolResult, error) {
				return provider.ToolResult{Text: "result of " + c.ID}, nil
			},
		})
		out <- outcome{r, err}
	}()
	return <-turns, kinds, out
}

func newSession(t *testing.T) (*Provider, provider.Session, chan *Turn) {
	t.Helper()
	turns := make(chan *Turn, 1)
	p := New(func(turn *Turn) { turns <- turn })
	t.Cleanup(func() { p.Close() })
	s, err := p.CreateSession(t.Context(), provider.SessionConfig{ID: "s", Model: Model})
	check(t, err)
	return p, s, turns
}

func TestTurn(t *testing.T) {
	p, s, turns := newSession(t)
	turn, kinds, out := start(t, t.Context(), s, turns, "one")
	turn.Say("looking")
	results := turn.Call(provider.ToolCall{ID: "a", Name: "bash"}, provider.ToolCall{ID: "b", Name: "bash"})
	if len(results) != 2 || results[1].Text != "result of b" {
		t.Fatal(results)
	}
	st, err := s.Status(t.Context())
	check(t, err)
	if _, err := s.Run(t.Context(), provider.RunRequest{RunID: "two"}, provider.Handlers{}); !errors.Is(err, provider.ErrSessionBusy) || st.State != provider.SessionRunning {
		t.Fatal(err, st)
	}
	steer := provider.SteerRequest{Run: *st.RunRef, MessageID: "m", Text: "also this"}
	if r, err := s.Steer(t.Context(), steer); err != nil || r.State != provider.SteerPending {
		t.Fatal(r, err)
	}
	if _, err := s.Steer(t.Context(), steer); !errors.Is(err, provider.ErrSteerBusy) {
		t.Fatal(err)
	}
	turn.Record(<-turn.Steers)
	turn.Finish("done")
	if o := <-out; o.err != nil || o.result.Text != "done" || o.result.FinalSequence != 7 || len(*kinds) != 7 {
		t.Fatal(o, *kinds)
	}
	st, err = s.Status(t.Context())
	check(t, err)
	if st.State != provider.SessionIdle || len(st.LastCommitted.Steers) != 1 || p.Stats().ActiveRuns != 0 {
		t.Fatal(st)
	}
	if _, err := s.Steer(t.Context(), steer); !errors.Is(err, provider.ErrStaleRun) {
		t.Fatal(err)
	}
}

func TestRecovery(t *testing.T) {
	_, s, turns := newSession(t)
	ctx, cancel := context.WithCancel(t.Context())
	turn, _, out := start(t, ctx, s, turns, "cancelled")
	cancel()
	if o := <-out; !errors.Is(o.err, context.Canceled) || !errors.Is(o.err, provider.ErrSessionLost) {
		t.Fatal(o)
	}
	turn.Say("too late") // Returns, although nobody listens.
	report, err := s.InspectRecovery(t.Context())
	check(t, err)
	if report.CanAdopt || report.NativeState != provider.NativeRunInterrupted {
		t.Fatal(report)
	}
	if _, err := s.Run(t.Context(), provider.RunRequest{RunID: "next"}, provider.Handlers{}); !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal(err)
	}
	check(t, s.Rollback(t.Context()))

	turn, _, out = start(t, t.Context(), s, turns, "completed")
	turn.Lose(provider.NativeRunCompleted, "done")
	if o := <-out; !errors.Is(o.err, provider.ErrSessionLost) {
		t.Fatal(o)
	}
	report, err = s.InspectRecovery(t.Context())
	check(t, err)
	if !report.CanAdopt || len(report.Items) != 2 || report.Items[0] != (provider.UserMessage{Text: "hello"}) {
		t.Fatal(report)
	}
	if _, err := s.Adopt(t.Context(), provider.Adoption{RunID: "completed", EvidenceID: "old", FinalSequence: 1, Reconciled: true}); !errors.Is(err, provider.ErrRecoveryChanged) {
		t.Fatal(err)
	}
	r, err := s.Adopt(t.Context(), provider.Adoption{RunID: "completed", EvidenceID: report.EvidenceID, FinalSequence: 1, Reconciled: true})
	if err != nil || r.RunID != "completed" {
		t.Fatal(r, err)
	}
	if _, err := s.InspectRecovery(t.Context()); !errors.Is(err, provider.ErrNoRecoveryRequired) {
		t.Fatal(err)
	}
}

// A message can come between the last look for one and the end of the turn.
func TestLateSteer(t *testing.T) {
	_, s, turns := newSession(t)
	turn, kinds, out := start(t, t.Context(), s, turns, "one")
	st, err := s.Status(t.Context())
	check(t, err)
	attempt := st.RunRef.AttemptID
	if _, err := s.Steer(t.Context(), provider.SteerRequest{Run: *st.RunRef, MessageID: "late", Text: "also this"}); err != nil {
		t.Fatal(err)
	}
	turn.Finish("done")
	o := <-out
	check(t, o.err)
	st, err = s.Status(t.Context())
	check(t, err)
	want := provider.SteerReceipt{AttemptID: attempt, MessageID: "late", State: provider.SteerRejected}
	if got := st.LastCommitted.Steers; len(*kinds) != 1 || len(got) != 1 || got[0] != want {
		t.Fatal(got, *kinds)
	}
}
