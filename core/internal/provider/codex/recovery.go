package codex

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
	"github.com/acentricai/projects/core/internal/provider/internal/media"
	"github.com/acentricai/projects/core/internal/provider/internal/recovery"
)

type savedBlock struct{ Type, Text, ImageURL string }
type savedItem struct {
	Type, ClientID, ID, Text, Phase string
	Content                         json.RawMessage
	Namespace, Tool, Status         string
	Arguments                       json.RawMessage
	ContentItems                    []savedBlock
	Success                         *bool
}
type savedTurn struct {
	ID, Status, ItemsView string
	Items                 []savedItem
}

// InspectRecovery reads the newest turn and its predecessor without
// starting or resuming a thread. Never search older turns for a match.
func (p *Provider) InspectRecovery(ctx context.Context, id string) (provider.RecoveryReport, error) {
	var report provider.RecoveryReport
	err := p.withPending(ctx, id, func(ctx context.Context, key string, s *session, b binding) error {
		var err error
		report, _, err = s.srv.inspect(ctx, b)
		return err
	})
	if err != nil {
		return provider.RecoveryReport{}, err
	}
	return report, nil
}

func (srv *server) inspect(ctx context.Context, b binding) (provider.RecoveryReport, string, error) {
	report := recovery.New(b.Record)
	report.CanRollback = b.FirstRun
	if b.ReturnSource != "" {
		err := srv.verifyTail(ctx, b.ReturnSource, b.LastTurn)
		if err != nil && !errors.Is(err, ErrSessionLost) {
			return report, "", err
		}
		report.CanRollback = err == nil
	}
	if b.PromptID == "" && b.LastTurn == "" {
		return report, "", nil
	}
	turns, err := srv.recentTurns(ctx, b.Thread, "full")
	if errors.Is(err, ErrSessionLost) {
		return report, "", nil
	}
	if err != nil {
		return report, "", err
	}
	report.Ended = b.ended(turns)
	if b.ReturnSource == "" {
		report.CanRollback = b.FirstRun || b.canFork(turns)
	}
	if b.PromptID != "" {
		inspectTurns(&report, b, turns)
	}
	var last string
	if report.CanAdopt {
		last = turns[0].ID
		recovery.Identify(&report, b.Record, b.Thread, last)
	}
	return report, last, ctx.Err()
}

func (p *Provider) Adopt(ctx context.Context, id string, ack provider.Adoption) (provider.Result, error) {
	var result provider.Result
	err := p.withPending(ctx, id, func(ctx context.Context, key string, s *session, b binding) error {
		report, last, err := s.srv.inspect(ctx, b)
		if err != nil {
			return err
		}
		result, err = recovery.Acknowledge(report, ack)
		if err != nil {
			return err
		}
		b.LastTurn = last
		b.FirstRun = false
		b.ReturnSource = ""
		// History does not expose the cumulative usage at this position.
		// Skip one delta to avoid charging the recovered turn to the next Run.
		b.Usage = &counts{}
		b.SteerLog = slices.Clone(b.SteerLog)
		for i, receipt := range report.Steers {
			b.SteerLog[i].Receipt = receipt
		}
		result = b.Record.Adopt(result)
		if err := ctx.Err(); err != nil {
			return err
		}
		return p.profile.record(key, b)
	})
	if err != nil {
		return provider.Result{}, err
	}
	return result, nil
}

func (p *Provider) withPending(ctx context.Context, id string, fn func(context.Context, string, *session, binding) error) error {
	ctx, release, err := p.runtime.Begin(ctx, adapter.Request{SessionID: id}, nil)
	if err != nil {
		return err
	}
	defer release()
	key := digest([]byte(id))
	b := p.profile.lookup(key)
	if !b.Pending {
		return provider.ErrNoRecoveryRequired
	}
	p.runtime.Previous(id, b.LastCommitted)
	s, err := p.checkout(ctx, key)
	if err != nil {
		return err
	}
	defer p.checkin(key, s)
	if err := p.checkExecution(ctx, s.srv); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(ctx, key, s, b)
}

func (srv *server) recentTurns(ctx context.Context, thread, view string) ([]savedTurn, error) {
	var page struct{ Data []savedTurn }
	if err := srv.call(ctx, "thread/turns/list", obj{"threadId": thread, "sortDirection": "desc", "itemsView": view, "limit": 2}, &page); err != nil {
		return nil, err
	}
	if page.Data == nil {
		return nil, ErrProtocol
	}
	return page.Data, nil
}

// ended says whether the attempt is certainly over. All turns share one server, and
// it may go on with a turn whose interruption nobody confirmed. If the newest turn is
// not the attempt, its request may still be on the way.
func (b binding) ended(turns []savedTurn) bool {
	if b.PromptID == "" || len(turns) == 0 || turns[0].ID == b.LastTurn ||
		!slices.ContainsFunc(turns[0].Items, func(i savedItem) bool { return i.Type == "userMessage" && i.ClientID == b.PromptID }) {
		return false
	}
	switch turns[0].Status {
	case "completed", "interrupted", "failed":
		return true
	}
	return false
}

func inspectTurns(report *provider.RecoveryReport, b binding, turns []savedTurn) {
	if len(turns) == 0 {
		return
	}
	t := turns[0]
	if t.ID == "" || t.ItemsView != "full" {
		return
	}
	if t.ID == b.LastTurn {
		if t.Status == "completed" {
			report.NativeState = provider.NativeRunAbsent
			report.ItemsPartial = false
		}
		return
	}
	if b.LastTurn == "" && len(turns) > 1 {
		return
	}
	if b.LastTurn != "" && (len(turns) < 2 || turns[1].ID != b.LastTurn || turns[1].Status != "completed") {
		return
	}
	var items []provider.Item
	receipts := slices.Clone(report.Steers)
	next := 0
	partial := false
	final := false
	for _, v := range t.Items {
		switch v.Type {
		case "userMessage":
			user, layout, ok := userMessage(v.Content)
			if !ok {
				return
			}
			if len(items) == 0 {
				if v.ClientID != b.PromptID || !slices.Equal(b.PromptLayout, layout) || user.ImageDigest != b.PromptImages {
					return
				}
				items = append(items, user)
				continue
			}
			for next < len(receipts) && receipts[next].State == provider.SteerRejected {
				next++
			}
			if next >= len(receipts) || b.SteerLog[next].ClientID != v.ClientID || !slices.Equal(layout, b.SteerLog[next].Layout) || b.SteerLog[next].Digest != checkpoint.TextDigest(user.Text) || user.ImageDigest != b.SteerLog[next].ImageDigest {
				return
			}
			receipts[next].State = provider.SteerRecorded
			items = append(items, provider.SteerMessage{MessageID: receipts[next].MessageID, Text: user.Text, ImageDigest: user.ImageDigest})
			next++
			final = false
		case "agentMessage":
			final = v.Phase == "" || v.Phase == "final_answer"
			items = append(items, provider.AssistantMessage{Text: v.Text})
		case "dynamicToolCall":
			if v.Namespace != "" || !toolName.MatchString(v.Tool) {
				partial = true
				continue
			}
			items = append(items, provider.ToolCall{ID: v.ID, Name: v.Tool, Arguments: v.Arguments})
			// Failed calls may be synthetic interruptions from the harness.
			if result, ok := v.toolResult(); ok {
				items = append(items, result)
			}
		case "reasoning", "contextCompaction":
		default:
			partial = true
		}
	}
	if len(items) == 0 {
		return
	}
	if _, ok := items[0].(provider.UserMessage); !ok {
		return
	}
	state := provider.NativeRunUnknown
	switch t.Status {
	case "completed":
		state = provider.NativeRunCompleted
	case "interrupted", "failed":
		state = provider.NativeRunInterrupted
	}
	report.Steers = receipts
	recovery.Project(report, state, items, partial || !final)
}

// Project only unambiguous successful replies in the format sent by the adapter.
func (v savedItem) toolResult() (provider.ToolFinished, bool) {
	var zero provider.ToolFinished
	blocks := v.ContentItems
	if v.Status != "completed" || v.Success == nil || !*v.Success || len(blocks) == 0 {
		return zero, false
	}
	result := provider.ToolFinished{CallID: v.ID}
	if blocks[0].Type == "inputText" {
		result.Result.Text = blocks[0].Text
		blocks = blocks[1:]
	}
	if len(blocks) > media.MaxImages {
		return zero, false
	}
	var images []provider.Image
	for _, block := range blocks {
		im, ok := inlineImage(block.ImageURL)
		if block.Type != "inputImage" || !ok {
			return zero, false
		}
		images = append(images, im)
	}
	if media.Validate(images) != nil {
		return zero, false
	}
	result.ImageDigest = provider.DigestImages(images)
	return result, true
}
