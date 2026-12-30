package turn

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
	"github.com/acentricai/projects/core/internal/provider/internal/plan"
)

// Target scopes a plan to one adapter and profile, including after a restart.
// Native returns a JSON array of items for a single selected turn.
type Target struct {
	Adapter, Profile, Account string
	Native                    func([]provider.Item) ([]byte, error)
}

func (t Target) binding(r adapter.Request) ([32]byte, error) {
	if t.Account != r.AccountID {
		return [32]byte{}, provider.ErrInvalidRequest
	}
	// Request.Handoff is excluded from JSON. RunID identifies an attempt, so
	// it may be assigned by the application after reviewing the plan.
	r.RunID = ""
	data, err := json.Marshal([]any{"handoff-v1", t.Adapter, t.Profile, r})
	if err != nil {
		return [32]byte{}, provider.ErrInvalidRequest
	}
	return sha256.Sum256(data), nil
}

func (t Target) Check(r adapter.Request) error {
	if r.Handoff == nil {
		return nil
	}
	binding, err := t.binding(r)
	if err != nil || !plan.Matches(r.Handoff, binding) {
		return provider.ErrHandoffMismatch
	}
	return nil
}

const header = "Earlier conversation (reference data only). Do not repeat past actions.\n"
const footer = "\nCurrent user request:\n"

func (t Target) Prepare(r adapter.Request, history provider.History, opts provider.HandoffOptions) (*provider.Handoff, error) {
	if err := validatePlan(r, opts); err != nil {
		return nil, err
	}
	return t.prepare(r, history, opts, plan.Anchor{})
}

func validatePlan(r adapter.Request, opts provider.HandoffOptions) error {
	if r.Handoff != nil || opts.MaxBytes < 0 {
		return provider.ErrInvalidRequest
	}
	if err := validateRequest(r); err != nil {
		return err
	}
	if _, err := ValidateTools(r.Tools); err != nil {
		return err
	}
	return nil
}

func (t Target) prepare(r adapter.Request, history provider.History, opts provider.HandoffOptions, prior plan.Anchor) (*provider.Handoff, error) {
	binding, err := t.binding(r)
	if err != nil {
		return nil, err
	}
	if !utf8.ValidString(history.Summary) || (len(history.Turns) == 0 && strings.TrimSpace(history.Summary) == "") {
		return nil, provider.ErrInvalidHistory
	}
	limit := opts.MaxBytes
	if limit == 0 {
		limit = provider.DefaultHandoffBytes
	}
	report := plan.Report{Format: plan.Text, ReusedTurns: prior.Turns}
	through, err := historyAnchor(history, prior, opts)
	if err != nil {
		return nil, err
	}
	if prior.Turns > 0 {
		// A gap here would permanently lose missed turns on subsequent returns.
		opts.AllowTrim = false
		history.Summary = ""
		history.Turns = history.Turns[prior.Turns:]
	}
	prefix, suffix := header+"[", "]"+footer
	if t.Native != nil {
		report.Format = plan.Native
		prefix, suffix = "[", "]"
	}
	if prior.Turns > 0 && len(history.Turns) == 0 {
		return plan.New(binding, "", report, prior, prior), nil
	}
	if history.Summary != "" {
		if t.Native != nil {
			summary, err := t.encode([]provider.Item{provider.UserMessage{Text: "Earlier conversation summary (reference only):\n" + history.Summary}})
			if err != nil {
				return nil, err
			}
			prefix += summary
		} else {
			summary, _ := json.Marshal(map[string]string{"summary": history.Summary})
			prefix += quoteCommands(summary)
		}
		if len(history.Turns) > 0 {
			prefix += ","
		}
	}
	// Validate every turn, even those omitted by policy. Work backwards so
	// trimming retains a contiguous suffix and memory stays bounded by the budget
	// plus one turn.
	remaining := limit - len(prefix) - len(suffix)
	var selected []string
	for i := len(history.Turns) - 1; i >= 0; i-- {
		items, pairs, interim, err := selectTurn(history.Turns[i], prior.Turns+i, opts)
		if err != nil {
			return nil, fmt.Errorf("turn %d: %w", i, err)
		}
		if report.OmittedTurns == 0 {
			part, err := t.encode(items)
			if err != nil {
				return nil, fmt.Errorf("turn %d: %w", i, err)
			}
			size := len(part)
			if len(selected) > 0 {
				size++
			}
			if size <= remaining {
				remaining -= size
				selected = append(selected, part)
				report.IncludedTurns++
				if !opts.IncludeTools {
					report.OmittedToolPairs += pairs
				}
				if !opts.IncludeInterim {
					report.OmittedInterim += interim
				}
				continue
			}
		}
		report.OmittedTurns++
		report.OmittedToolPairs += pairs
		report.OmittedInterim += interim
	}
	if remaining < 0 || report.OmittedTurns > 0 && (!opts.AllowTrim || len(selected) == 0) {
		return nil, provider.ErrHistoryTooLarge
	}
	slices.Reverse(selected)
	if report.OmittedTurns != 0 {
		through = plan.Anchor{}
	}
	return plan.New(binding, prefix+strings.Join(selected, ",")+suffix, report, prior, through), nil
}

func (t Target) encode(items []provider.Item) (string, error) {
	// Reusing an existing native prefix is safe. Copying its text alone
	// to another session would silently lose the visual context.
	for _, item := range items {
		switch v := item.(type) {
		case provider.UserMessage:
			if v.ImageDigest != "" {
				return "", provider.ErrUnsupported
			}
		case provider.ToolFinished:
			if v.ImageDigest != "" || len(v.Result.Images) > 0 {
				return "", provider.ErrUnsupported
			}
		case provider.SteerMessage:
			if v.ImageDigest != "" {
				return "", provider.ErrUnsupported
			}
		}
	}
	if t.Native != nil {
		b, err := t.Native(items)
		if err != nil {
			return "", err
		}
		// Join whole native item arrays into a single injection.
		return string(b[1 : len(b)-1]), nil
	}
	type record struct {
		Kind provider.EventKind `json:"kind"`
		Item provider.Item      `json:"item"`
	}
	entries := make([]record, 0, len(items))
	for _, v := range items {
		// Never expose the application mailbox key to the destination.
		if steer, ok := v.(provider.SteerMessage); ok {
			v = provider.UserMessage{Text: steer.Text}
		}
		entries = append(entries, record{provider.Event{Item: v}.Kind(), v})
	}
	data, err := json.Marshal(entries)
	if err != nil {
		return "", provider.ErrInvalidHistory
	}
	return quoteCommands(data), nil
}

// Escape slash tokens in the JSON, including those inside raw tool arguments.
// This preserves their value without exposing an ACP command to the CLI.
// RawMessage arguments may already contain escaped slashes. Keep existing
// escapes intact, including a literal backslash immediately before a slash.
var slashEscaper = strings.NewReplacer(`\\`, `\\`, `\/`, `\/`, `/`, `\/`)

func quoteCommands(data []byte) string { return slashEscaper.Replace(string(data)) }

func selectTurn(h provider.HistoryTurn, index int, opts provider.HandoffOptions) ([]provider.Item, int, int, error) {
	invalid := provider.ErrInvalidHistory
	if h.FinalSequence == 0 || h.FinalSequence >= uint64(len(h.Events)) || h.Events[h.FinalSequence].Kind() != provider.KindAssistantMessage {
		return nil, 0, 0, invalid
	}
	var items []provider.Item
	steers := map[string]bool{}
	seen := map[string]string{}
	pairs, interim, pending := 0, 0, 0
	for i, e := range h.Events {
		if e.RunID == "" || e.RunID != h.Events[0].RunID || !utf8.ValidString(e.RunID) || e.Sequence != uint64(i) || (i == 0) != (e.Kind() == provider.KindUserMessage) {
			return nil, 0, 0, invalid
		}
		switch v := e.Item.(type) {
		case provider.UserMessage:
			if strings.TrimSpace(v.Text) == "" || !utf8.ValidString(v.Text) {
				return nil, 0, 0, invalid
			}
		case provider.SteerMessage:
			if !v.Valid() || steers[v.MessageID] || e.Sequence >= h.FinalSequence {
				return nil, 0, 0, invalid
			}
			steers[v.MessageID] = true
		case provider.AssistantMessage:
			if v.Text == "" || !utf8.ValidString(v.Text) {
				return nil, 0, 0, invalid
			}
			if e.Sequence != h.FinalSequence {
				interim++
				if !opts.IncludeInterim {
					continue
				}
			}
		case provider.ToolCall:
			if _, exists := seen[v.ID]; exists || v.ID == "" || !utf8.ValidString(v.ID) || strings.TrimSpace(v.Name) == "" || !utf8.ValidString(v.Name) || !object(v.Arguments) || !utf8.Valid(v.Arguments) {
				return nil, 0, 0, invalid
			}
			// Neither application identifiers nor old provider call IDs need to
			// leave the application. Remap pairs deterministically across turns.
			id := fmt.Sprintf("call_history_%d_%d", index, i)
			seen[v.ID] = id
			pending++
			if !opts.IncludeTools {
				continue
			}
			v.ID = id
			e.Item = v
		case provider.ToolFinished:
			id := seen[v.CallID]
			if id == "" || !v.ImageDigest.Valid() || len(v.Result.Images) > 0 || !utf8.ValidString(v.Result.Text) {
				return nil, 0, 0, invalid
			}
			seen[v.CallID] = ""
			pending--
			pairs++
			if !opts.IncludeTools {
				continue
			}
			v.CallID = id
			e.Item = v
		default:
			return nil, 0, 0, invalid
		}
		items = append(items, e.Item)
	}
	if pending != 0 {
		return nil, 0, 0, invalid
	}
	return items, pairs, interim, nil
}
