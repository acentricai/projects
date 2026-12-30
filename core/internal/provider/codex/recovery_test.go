package codex

import (
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
	"github.com/acentricai/projects/core/internal/provider/internal/recovery"
)

func TestInspectTurnBoundary(t *testing.T) {
	b := binding{LastTurn: "baseline"}
	b.Begin("run", time.Now(), "prompt")
	prior := savedTurn{ID: "baseline", Status: "completed", ItemsView: "full"}
	user := savedItem{Type: "userMessage", ClientID: "prompt", Content: []byte(`[{"type":"text","text":"input"}]`)}
	foreign := user
	foreign.ClientID = "other"
	final := savedItem{Type: "agentMessage", Text: "answer", Phase: "final_answer"}
	turn := func(status string, items ...savedItem) savedTurn {
		return savedTurn{ID: "new", Status: status, ItemsView: "full", Items: items}
	}
	for _, tc := range []struct {
		name  string
		turns []savedTurn
		want  provider.NativeRunState
		count int
		adopt bool
		ended bool
	}{
		{"no history", nil, provider.NativeRunUnknown, 0, false, false},
		{"unchanged", []savedTurn{prior}, provider.NativeRunAbsent, 0, false, false},
		{"missing baseline", []savedTurn{turn("completed", user, final)}, provider.NativeRunUnknown, 0, false, true},
		{"unrelated prompt", []savedTurn{turn("completed", foreign, final), prior}, provider.NativeRunUnknown, 0, false, false},
		{"extra prompt", []savedTurn{turn("completed", user, final, foreign), prior}, provider.NativeRunUnknown, 0, false, true},
		{"private reasoning", []savedTurn{turn("completed", user, savedItem{Type: "reasoning", Content: []byte(`["private"]`)}, final), prior}, provider.NativeRunCompleted, 2, true, true},
		{"commentary only", []savedTurn{turn("completed", user, savedItem{Type: "agentMessage", Text: "checking", Phase: "commentary"}), prior}, provider.NativeRunCompleted, 2, false, true},
		{"interrupted with answer", []savedTurn{turn("interrupted", user, final), prior}, provider.NativeRunInterrupted, 2, false, true},
		{"in progress", []savedTurn{turn("inProgress", user, final), prior}, provider.NativeRunUnknown, 2, false, false},
		{"synthetic failure", []savedTurn{turn("completed", user, savedItem{Type: "dynamicToolCall", ID: "tool", Tool: "lookup", Arguments: []byte("{}"), Status: "failed", ContentItems: []savedBlock{{Type: "inputText", Text: "interrupted"}}}, final), prior}, provider.NativeRunCompleted, 3, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := recovery.New(b.Record)
			inspectTurns(&report, b, tc.turns)
			if report.NativeState != tc.want || len(report.Items) != tc.count || report.CanAdopt != tc.adopt || b.ended(tc.turns) != tc.ended {
				t.Fatal(report)
			}
		})
	}
}

func TestInspectSteeringEvidence(t *testing.T) {
	var b binding
	b.Begin("run", time.Now(), "prompt")
	b.SteerLog = []checkpoint.SteerIntent{
		{Receipt: provider.SteerReceipt{MessageID: "rejected", AttemptID: "a", State: provider.SteerRejected}, ClientID: "no", Digest: checkpoint.TextDigest("skip")},
		{Receipt: provider.SteerReceipt{MessageID: "one", AttemptID: "a", State: provider.SteerRecorded}, ClientID: "1", Digest: checkpoint.TextDigest("same")},
		{Receipt: provider.SteerReceipt{MessageID: "two", AttemptID: "a", State: provider.SteerPending}, ClientID: "2", Digest: checkpoint.TextDigest("same")},
	}
	user := func(id string) savedItem {
		return savedItem{Type: "userMessage", ClientID: id, Content: []byte(`[{"type":"text","text":"same"}]`)}
	}
	final := savedItem{Type: "agentMessage", Text: "answer"}
	changed := user("2")
	changed.Content = []byte(`[{"type":"text","text":"other"}]`)
	for name, items := range map[string][]savedItem{
		"matched":   {user("1"), user("2"), final},
		"changed":   {user("1"), changed, final},
		"missing":   {user("1"), final},
		"reordered": {user("2"), user("1"), final},
		"foreign":   {user("1"), user("x"), final},
		"repeated":  {user("1"), user("1"), final},
		"late":      {user("1"), final, user("2")},
		"rejected":  {user("no"), user("1"), user("2"), final},
	} {
		t.Run(name, func(t *testing.T) {
			report := recovery.New(b.Record)
			inspectTurns(&report, b, []savedTurn{{ID: "new", Status: "completed", ItemsView: "full", Items: append([]savedItem{user("prompt")}, items...)}})
			if report.CanAdopt != (name == "matched") || report.Steers[0].State != provider.SteerRejected {
				t.Fatal(report)
			}
			if name == "matched" && (report.Steers[2].State != provider.SteerRecorded || report.Items[2].(provider.SteerMessage).MessageID != "two") {
				t.Fatal(report)
			}
		})
	}
}
