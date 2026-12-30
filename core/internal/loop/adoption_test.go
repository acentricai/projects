package loop

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func TestRecoveryToolOrder(t *testing.T) {
	first := provider.ToolCall{ID: "one", Name: "bash", Arguments: json.RawMessage(`{"command":"echo ok && echo done"}`)}
	second := provider.ToolCall{ID: "two", Name: "bash", Arguments: json.RawMessage(`{"command":"pwd"}`)}
	one := provider.ToolFinished{CallID: "one", Result: provider.ToolResult{Text: "ok\ndone"}}
	two := provider.ToolFinished{CallID: "two", Result: provider.ToolResult{Text: "~"}}
	w, x, s := cut(t)
	w.write(func(tx *store.Tx) error { _, err := tx.Exec(`UPDATE turns SET state='active'`); return err })
	w.send(x.Subject, "edit", team.Direct)
	b, err := w.steer(x, "attempt")
	check(t, err)
	edit := provider.SteerMessage{MessageID: "edit", Text: b.text}
	live := []provider.Item{first, second, said("working"), edit, two, one}
	for i, item := range live {
		check(t, w.record(x, uint64(i+1), item, b))
	}
	w.write(func(tx *store.Tx) error { return w.loop.uncertain(tx, x) })
	before := w.transcript(x.Subject)
	s.report.Steers = []provider.SteerReceipt{{MessageID: "edit", AttemptID: "attempt", State: provider.SteerRecorded}}
	s.report.Items = []provider.Item{s.report.Items[0], second, two, first, one, said("working"), edit, said("answer")}
	check(t, w.loop.reconcile(t.Context(), x, s))
	log := w.transcript(x.Subject)
	if len(log) != len(before)+1 || log[len(before)].Event.Item != said("answer") || s.adopted != 1 || s.back != 0 {
		t.Fatal("expected adoption with one appended answer", log)
	}
	for i, e := range before {
		if log[i].Position != e.Position || !sameItem(log[i].Event.Item, e.Event.Item) {
			t.Fatal("reordered the live transcript", i)
		}
	}
	equal(t, "states", states(w.inputs(x.Subject)), Delivered, Delivered)
}

func TestRecoveryToolMismatch(t *testing.T) {
	user := provider.UserMessage{Text: "question"}
	call := provider.ToolCall{ID: "a", Name: "bash", Arguments: json.RawMessage(`{"command":"pwd"}`)}
	result := provider.ToolFinished{CallID: "a", Result: provider.ToolResult{Text: "~"}}
	edit := provider.SteerMessage{MessageID: "edit", Text: "new instructions"}
	expected := []provider.Item{user, call, result, edit, said("working"), said("done")}
	var events []provider.Event
	for _, v := range expected {
		events = append(events, provider.Event{Item: v})
	}
	for name, mutate := range map[string]func([]provider.Item){
		"result before call": func(a []provider.Item) { a[1], a[2] = a[2], a[1] },
		"missing result":     func(a []provider.Item) { a[2] = said("ok") },
		"duplicate result":   func(a []provider.Item) { a[4] = result },
		"duplicate call":     func(a []provider.Item) { a[4] = call },
		"wrong name":         func(a []provider.Item) { c := call; c.Name = "send_message"; a[1] = c },
		"wrong ID":           func(a []provider.Item) { c, r := call, result; c.ID, r.CallID = "b", "b"; a[1], a[2] = c, r },
		"wrong arguments":    func(a []provider.Item) { c := call; c.Arguments = json.RawMessage(`{"command":"ls"}`); a[1] = c },
		"failed result":      func(a []provider.Item) { r := result; r.Result.IsError = true; a[2] = r },
		"changed result":     func(a []provider.Item) { r := result; r.Result.Text = "other"; a[2] = r },
		"message order":      func(a []provider.Item) { a[3], a[4] = a[4], a[3] },
	} {
		a := slices.Clone(expected)
		mutate(a)
		if matches(events, a) {
			t.Error(name)
		}
	}
}

func TestMismatchedCompletionRollsBack(t *testing.T) {
	w, x, s := cut(t)
	call := provider.ToolCall{ID: "notify", Name: "send_message", Arguments: json.RawMessage(`{"text":"sent"}`)}
	w.write(func(tx *store.Tx) error { _, err := tx.Exec(`UPDATE turns SET state='active'`); return err })
	check(t, w.record(x, 1, call, batch{}))
	w.write(func(tx *store.Tx) error { return w.loop.uncertain(tx, x) })
	w.loop.tools = witness{newGates()}
	s.report.Items = []provider.Item{s.report.Items[0], call, provider.ToolFinished{CallID: "notify", Result: provider.ToolResult{Text: "not local evidence"}}, said("answer")}
	s.lose = true
	want(t, w.loop.reconcile(t.Context(), x, s), provider.ErrWorkerLost)
	check(t, w.loop.reconcile(t.Context(), x, s))
	if w.outcome(x) != "rolled_back" || s.adopted != 0 || s.back != 1 {
		t.Fatal(s)
	}
	_, b, err := w.begin(x.Subject, "next")
	check(t, err)
	if !strings.Contains(b.text, "seen by a witness") || !strings.Contains(b.text, "original") || strings.Contains(b.text, "not local evidence") {
		t.Fatal(b.text)
	}
}

// A safe rollback point is not permission to change a different run, or to
// discard a recoverable answer because local storage failed.
func TestRollbackBoundary(t *testing.T) {
	for _, reason := range []string{"another run", "storage failure", "steer mismatch"} {
		t.Run(reason, func(t *testing.T) {
			w, x, s := cut(t)
			switch reason {
			case "another run":
				s.report.RunID = "other"
			case "storage failure":
				w.write(func(tx *store.Tx) error {
					_, err := tx.Exec(`CREATE TRIGGER stop BEFORE INSERT ON transcript BEGIN SELECT RAISE(ABORT,'write failed'); END`)
					return err
				})
			case "steer mismatch":
				s.report.Steers = []provider.SteerReceipt{{MessageID: "late", AttemptID: "attempt", State: provider.SteerRecorded}}
			}
			err := w.loop.reconcile(t.Context(), x, s)
			if reason == "steer mismatch" {
				check(t, err)
				if s.back != 1 || w.outcome(x) != "rolled_back" {
					t.Fatal("did not use the safe rollback point")
				}
			} else if err == nil || s.back != 0 || w.outcome(x) != "uncertain" {
				t.Fatal("an unsafe rollback", err)
			}
			if s.adopted != 0 || len(w.transcript(x.Subject)) != 1 {
				t.Fatal("stored an unverified answer")
			}
		})
	}
}
