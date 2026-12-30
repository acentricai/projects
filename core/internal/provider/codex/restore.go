package codex

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/turn"
)

// Restore seeds a new durable thread with trusted, application-saved text
// and settled tool calls. Use the same configuration as Run with empty Input.
// No inference or tool execution occurs. The next Run supplies new input.
func (p *Provider) Restore(ctx context.Context, config provider.Request, history []provider.Item) error {
	if config.Handoff != nil || len(config.Images) > 0 {
		return provider.ErrInvalidRequest
	}
	if len(config.Layout) > 0 || config.Input != "" {
		return errors.New("codex: restore requires empty input")
	}
	if _, err := turn.ValidateTools(config.Tools); err != nil {
		return err
	}
	items, err := encodeHistory(history)
	if err != nil {
		return err
	}
	return p.withSession(ctx, config, nil, func(ctx context.Context, s *session, _ *binding) (provider.Result, error) {
		return provider.Result{}, s.inject(ctx, items)
	})
}

func (s *session) inject(ctx context.Context, items any) error {
	return s.srv.call(ctx, "thread/inject_items", obj{"threadId": s.id, "items": items}, nil)
}

var ErrHistory = errors.New("codex: invalid or unresolved history")

func encodeHistory(events []provider.Item) ([]obj, error) {
	items := make([]obj, 0, len(events))
	seen := map[string]bool{}
	// Tool IDs are scoped to an application run. Native injected history
	// requires distinct IDs across the whole thread, so rename collisions
	// and their matching outputs only at user-message boundaries.
	used := map[string]bool{}
	pending := map[string]string{}
	serial := 0
	for _, e := range events {
		switch v := e.(type) {
		case provider.UserMessage:
			if v.ImageDigest != "" {
				return nil, provider.ErrUnsupported
			}
			clear(seen)
			if len(pending) != 0 || v.Text == "" {
				return nil, ErrHistory
			}
			items = append(items, obj{"type": "message", "role": "user", "content": []obj{{"type": "input_text", "text": v.Text}}})
		case provider.SteerMessage:
			if v.ImageDigest != "" {
				return nil, provider.ErrUnsupported
			}
			if !v.Valid() {
				return nil, ErrHistory
			}
			items = append(items, obj{"type": "message", "role": "user", "content": []obj{{"type": "input_text", "text": v.Text}}})
		case provider.AssistantMessage:
			items = append(items, obj{"type": "message", "role": "assistant", "content": []obj{{"type": "output_text", "text": v.Text}}})
		case provider.ToolCall:
			var args map[string]any
			if v.ID == "" || seen[v.ID] || !toolName.MatchString(v.Name) || json.Unmarshal(v.Arguments, &args) != nil || args == nil {
				return nil, ErrHistory
			}
			seen[v.ID] = true
			id := v.ID
			for used[id] {
				serial++
				id = "call_restored_" + strconv.Itoa(serial)
			}
			used[id] = true
			pending[v.ID] = id
			items = append(items, obj{"type": "function_call", "call_id": id, "name": v.Name, "arguments": string(v.Arguments)})
		case provider.ToolFinished:
			if v.ImageDigest != "" || len(v.Result.Images) > 0 {
				return nil, provider.ErrUnsupported
			}
			id, ok := pending[v.CallID]
			if !ok {
				return nil, ErrHistory
			}
			delete(pending, v.CallID)
			text := v.Result.Text
			if v.Result.IsError {
				text = "Tool error: " + text
			}
			items = append(items, obj{"type": "function_call_output", "call_id": id, "output": text})
		default:
			return nil, ErrHistory
		}
	}
	if len(items) == 0 || len(pending) != 0 {
		return nil, ErrHistory
	}
	return items, nil
}
