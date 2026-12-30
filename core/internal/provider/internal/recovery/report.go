// Package recovery projects native history without delivering application events.
package recovery

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
)

func New(r checkpoint.Record) provider.RecoveryReport {
	report := provider.RecoveryReport{NativeState: provider.NativeRunUnknown, ItemsPartial: true}
	if r.Compaction != nil {
		report.Compaction = new(*r.Compaction)
		report.CanRollback = true
	}
	if r.Interrupted != nil {
		report.RunID = r.Interrupted.RunID
	}
	for _, entry := range r.SteerLog {
		receipt := entry.Receipt
		if receipt.State != provider.SteerRejected {
			receipt.State = provider.SteerUncertain
		}
		report.Steers = append(report.Steers, receipt)
	}
	return report
}

// Project keeps only unambiguous visible items. A missing or repeated
// result, or a result before its call, prevents a complete projection.
func Project(report *provider.RecoveryReport, state provider.NativeRunState, items []provider.Item, partial bool) {
	report.NativeState = state
	steers := make(map[string]bool)
	seen := make(map[string]bool)
	for _, item := range items {
		switch v := item.(type) {
		case provider.UserMessage:
			if len(report.Items) != 0 || v.Text == "" {
				partial = true
				continue
			}
		case provider.SteerMessage:
			if !v.Valid() || steers[v.MessageID] || len(report.Items) == 0 {
				partial = true
				continue
			}
			steers[v.MessageID] = true
		case provider.AssistantMessage:
			if v.Text == "" {
				partial = true
				continue
			}
		case provider.ToolCall:
			args := bytes.TrimSpace(v.Arguments)
			if _, exists := seen[v.ID]; exists || v.ID == "" || v.Name == "" || len(args) == 0 || args[0] != '{' || !json.Valid(args) {
				partial = true
				continue
			}
			seen[v.ID] = true
		case provider.ToolFinished:
			if !seen[v.CallID] {
				partial = true
				continue
			}
			seen[v.CallID] = false
		default:
			partial = true
			continue
		}
		report.Items = append(report.Items, item)
	}
	for _, pending := range seen {
		partial = partial || pending
	}
	for _, receipt := range report.Steers {
		if receipt.State == provider.SteerRejected {
			continue
		}
		if receipt.State != provider.SteerRecorded || !steers[receipt.MessageID] {
			partial = true
		}
		delete(steers, receipt.MessageID)
	}
	if len(steers) > 0 {
		partial = true
	}
	var user, final bool
	if len(report.Items) > 0 {
		_, user = report.Items[0].(provider.UserMessage)
		_, final = report.Items[len(report.Items)-1].(provider.AssistantMessage)
	}
	report.ItemsPartial = partial || state != provider.NativeRunCompleted || !user || !final
	report.CanAdopt = !report.ItemsPartial && report.RunID != ""
}

// Identify binds review to the pending attempt, native session and tail,
// and every visible item. No native identifiers or text enter the receipt.
func Identify(report *provider.RecoveryReport, record checkpoint.Record, native, last string) {
	if !report.CanAdopt {
		return
	}
	if record.PromptID == "" || native == "" || last == "" {
		report.CanAdopt = false
		report.ItemsPartial = true
		return
	}
	data, err := json.Marshal([]any{record, native, last, report.Items})
	if err != nil {
		report.CanAdopt = false
		report.ItemsPartial = true
		return
	}
	report.EvidenceID = fmt.Sprintf("%x", sha256.Sum256(data))
}

// Acknowledge compares against a fresh read under the session reservation.
// Neither a caller-supplied message nor a guessed event count is committed.
func Acknowledge(report provider.RecoveryReport, ack provider.Adoption) (provider.Result, error) {
	var zero provider.Result
	if !report.CanAdopt || report.EvidenceID == "" || report.NativeState != provider.NativeRunCompleted || report.ItemsPartial || len(report.Items) == 0 {
		return zero, provider.ErrCannotAdopt
	}
	if !ack.Reconciled || ack.FinalSequence == 0 || ack.RunID == "" || ack.EvidenceID == "" {
		return zero, provider.ErrInvalidRequest
	}
	if ack.RunID != report.RunID || ack.EvidenceID != report.EvidenceID {
		return zero, provider.ErrRecoveryChanged
	}
	final, ok := report.Items[len(report.Items)-1].(provider.AssistantMessage)
	if !ok || final.Text == "" {
		return zero, provider.ErrCannotAdopt
	}
	return provider.Result{RunID: report.RunID, FinalSequence: ack.FinalSequence, Text: final.Text}, nil
}
