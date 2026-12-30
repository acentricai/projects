package claude

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
	"github.com/acentricai/projects/core/internal/provider/internal/recovery"
	"github.com/acentricai/projects/core/internal/provider/internal/session"
)

// The worker sends only the visible blocks following the saved checkpoint.
type inspection struct {
	Anchor, Matched, Absent, Partial bool
	Stop, Last                       string
	Blocks                           []struct {
		Type, Text, ID, Name string
		Layout               provider.InputLayout
		ImageDigest          provider.ImageDigest
		Arguments            json.RawMessage
	}
}

func (p *Provider) InspectRecovery(ctx context.Context, id string) (provider.RecoveryReport, error) {
	return p.sessions.Inspect(ctx, id, p.readHistory)
}

func (p *Provider) Adopt(ctx context.Context, account, id string, ack provider.Adoption) (provider.Result, error) {
	return p.sessions.Adopt(ctx, account, id, ack, p.readHistory)
}

func (p *Provider) readHistory(ctx context.Context, b session.Checkpoint, record checkpoint.Record, report *provider.RecoveryReport) (string, error) {
	prompt := record.PromptID
	reply, err := p.run(ctx, request{Summary: b.Summary, Inspect: true, Resume: b.Session, Last: b.Last, PromptID: prompt}, nil)
	if err != nil {
		return "", err
	}
	e := reply.Inspection
	if b.Last != "" {
		report.CanRollback = e.Anchor
	}
	if !e.Anchor || prompt == "" {
		return "", nil
	}
	if e.Absent && b.Last != "" {
		report.NativeState = provider.NativeRunAbsent
		report.ItemsPartial = false
		return "", nil
	}
	if !e.Matched {
		return "", nil
	}
	var items []provider.Item
	next := 0
	for _, v := range e.Blocks {
		switch v.Type {
		case "user":
			if !slices.Equal(v.Layout, record.PromptLayout) || v.ImageDigest != record.PromptImages {
				return "", nil
			}
			items = append(items, provider.UserMessage{Text: v.Text, ImageDigest: v.ImageDigest})
		case "steer":
			for next < len(record.SteerLog) && report.Steers[next].State == provider.SteerRejected {
				next++
			}
			if next == len(record.SteerLog) {
				return "", nil
			}
			intent := record.SteerLog[next]
			if !slices.Equal(v.Layout, intent.Layout) || v.ID != intent.ClientID || v.ImageDigest != intent.ImageDigest || checkpoint.TextDigest(v.Text) != intent.Digest {
				return "", nil
			}
			report.Steers[next].State = provider.SteerRecorded
			items = append(items, provider.SteerMessage{MessageID: intent.Receipt.MessageID, Text: v.Text, ImageDigest: v.ImageDigest})
			next++
		case "text":
			items = append(items, provider.AssistantMessage{Text: v.Text})
		case "tool_use":
			name, ok := strings.CutPrefix(v.Name, "mcp__app__")
			if !ok {
				e.Partial = true
				continue
			}
			items = append(items, provider.ToolCall{ID: v.ID, Name: name, Arguments: v.Arguments})
		case "tool_result":
			items = append(items, provider.ToolFinished{CallID: v.ID, ImageDigest: v.ImageDigest, Result: provider.ToolResult{Text: v.Text}})
		default:
			e.Partial = true
		}
	}
	state := provider.NativeRunInterrupted
	if e.Stop == "end_turn" {
		state = provider.NativeRunCompleted
	}
	recovery.Project(report, state, items, e.Partial)
	return e.Last, nil
}
