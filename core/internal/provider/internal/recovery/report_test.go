package recovery

import (
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
)

func TestCompletionRequiresWholeEvidence(t *testing.T) {
	user := provider.UserMessage{Text: "prompt"}
	final := provider.AssistantMessage{Text: "answer"}
	call := provider.ToolCall{ID: "t", Name: "lookup", Arguments: []byte("{}")}
	out := provider.ToolFinished{CallID: "t"}
	for _, tc := range []struct {
		name  string
		items []provider.Item
	}{
		{"missing prompt", []provider.Item{final}},
		{"missing final", []provider.Item{user, call, out}},
		{"duplicate prompt", []provider.Item{user, user, final}},
		{"unresolved", []provider.Item{user, call, final}},
		{"orphan", []provider.Item{user, out, final}},
		{"duplicate call", []provider.Item{user, call, call, out, final}},
		{"duplicate output", []provider.Item{user, call, out, out, final}},
		{"malformed arguments", []provider.Item{user, provider.ToolCall{ID: "t", Name: "lookup", Arguments: []byte("[]")}, out, final}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := New(checkpoint.Record{Interrupted: &provider.InterruptedRun{RunID: "run"}})
			Project(&report, provider.NativeRunCompleted, tc.items, false)
			if report.CanAdopt || !report.ItemsPartial {
				t.Fatal(report)
			}
		})
	}
}

func TestAdoptionIsBoundToReviewedEvidence(t *testing.T) {
	record := checkpoint.Record{Pending: true, PromptID: "prompt", Interrupted: &provider.InterruptedRun{RunID: "run"}}
	candidate := func(record checkpoint.Record, native, tail, text string) provider.RecoveryReport {
		report := New(record)
		Project(&report, provider.NativeRunCompleted, []provider.Item{provider.UserMessage{Text: "prompt"}, provider.AssistantMessage{Text: text}}, false)
		Identify(&report, record, native, tail)
		return report
	}
	original := candidate(record, "native", "last", "one")
	ack := provider.Adoption{RunID: "run", EvidenceID: original.EvidenceID, FinalSequence: 1, Reconciled: true}
	other := record
	other.PromptID = "new attempt with same RunID"
	for _, changed := range []provider.RecoveryReport{
		candidate(other, "native", "last", "one"),
		candidate(record, "foreign", "last", "one"),
		candidate(record, "native", "next", "one"),
		candidate(record, "native", "last", "edited"),
	} {
		if _, err := Acknowledge(changed, ack); !errors.Is(err, provider.ErrRecoveryChanged) {
			t.Fatal("accepted changed evidence", err)
		}
	}
	if _, err := Acknowledge(candidate(record, "native", "", "one"), ack); !errors.Is(err, provider.ErrCannotAdopt) {
		t.Fatal("missing native position", err)
	}
}
