package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
	"github.com/acentricai/projects/core/internal/provider/internal/recovery"
	"github.com/acentricai/projects/core/internal/provider/internal/session"
)

func (p *Provider) InspectRecovery(ctx context.Context, id string) (provider.RecoveryReport, error) {
	return p.sessions.Inspect(ctx, id, func(ctx context.Context, b session.Checkpoint, record checkpoint.Record, report *provider.RecoveryReport) (string, error) {
		return "", p.withClient(ctx, nil, nil, func(c *client, canFork bool) error {
			h := replay{last: b.Last, anchored: b.Last == "", multiple: len(record.SteerLog) > 0}
			h.layouts = []provider.InputLayout{record.PromptLayout}
			for _, s := range record.SteerLog {
				if s.Receipt.State != provider.SteerRejected {
					h.layouts = append(h.layouts, s.Layout)
				}
			}
			c.notify = h.accept
			var s setup
			err := c.call("session/load", obj{"sessionId": b.Session, "cwd": p.work, "mcpServers": []any{}}, &s)
			c.notify = nil
			if errors.Is(err, ErrSessionLost) {
				return nil
			}
			if err != nil {
				return err
			}
			if s.SessionID != "" && s.SessionID != b.Session {
				return ErrIsolation
			}
			if err := c.closeSession(b.Session); err != nil {
				return err
			}
			if !h.anchored {
				return nil
			}
			report.CanRollback = b.Last == "" || canFork
			// ACP has neither a client prompt UUID nor a persisted stop
			// reason. A visible answer alone cannot establish completion.
			if report.RunID != "" && !h.ambiguous && h.user {
				h.flush()
				if h.ambiguous {
					return nil
				}
				if len(h.items) > 0 {
					if user, ok := h.items[0].(provider.UserMessage); ok {
						if text, matches := originalPrompt(user.Text, record.PromptID); matches {
							user.Text = text
							user.ImageDigest = record.PromptImages
						}
						h.items[0] = user
					}
				}
				if len(record.SteerLog) > 0 && !matchSteers(h.items, record, report) {
					return nil
				}
				recovery.Project(report, provider.NativeRunUnknown, h.items, true)
			}
			return nil
		})
	})
}

type replay struct {
	last, kind, id            string
	anchored, ambiguous, user bool
	text                      strings.Builder
	items                     []provider.Item
	multiple                  bool
	order                     []string
	layouts                   []provider.InputLayout
	promptIndex, partIndex    int
}

func (h *replay) flush() {
	if h.kind == "user_message_chunk" {
		if h.partIndex != 0 {
			h.ambiguous = true
			return
		}
		h.promptIndex++
		h.order = append(h.order, "user")
		h.items = append(h.items, provider.UserMessage{Text: h.text.String()})
	} else if h.kind == "agent_message_chunk" {
		h.order = append(h.order, "assistant:"+h.id)
		h.items = append(h.items, provider.AssistantMessage{Text: h.text.String()})
	}
	h.text.Reset()
	h.kind, h.id = "", ""
}

func (h *replay) accept(u update) error {
	if h.ambiguous {
		return nil
	}
	if h.last != "" && u.SessionUpdate == "agent_message_chunk" && u.MessageID == h.last {
		if h.user {
			h.ambiguous = true
		}
		h.anchored = true
		return nil
	}
	if !h.anchored {
		return nil
	}
	switch u.SessionUpdate {
	case "agent_message_chunk", "user_message_chunk":
		var part struct{ Type, Text string }
		if json.Unmarshal(u.Content, &part) != nil || part.Type != "text" || (u.SessionUpdate == "agent_message_chunk" && u.MessageID == "") {
			h.ambiguous = true
			return nil
		}
		// ACP does not identify user chunks. Only group an exact declared
		// sequence of adjacent text blocks. The caller verifies the resulting
		// text against the submitted input before confirming any steer.
		if u.SessionUpdate == "user_message_chunk" && h.partIndex > 0 {
			if h.kind != u.SessionUpdate || h.id != u.MessageID {
				h.ambiguous = true
				return nil
			}
			h.text.WriteString("\n\n")
		} else if h.kind != u.SessionUpdate || h.id != u.MessageID || u.MessageID == "" {
			h.flush()
			if h.ambiguous {
				return nil
			}
			if u.SessionUpdate == "user_message_chunk" {
				if h.user && !h.multiple {
					h.ambiguous = true
					return nil
				}
				h.user = true
			} else if !h.user {
				h.ambiguous = true
				return nil
			}
			h.kind, h.id = u.SessionUpdate, u.MessageID
		}
		if u.SessionUpdate == "user_message_chunk" && h.promptIndex < len(h.layouts) {
			if layout := h.layouts[h.promptIndex]; len(layout) > 0 {
				// Layout sizes and digests describe the original bytes, not ACP quoting.
				if n := layout[h.partIndex].TextBytes; len(part.Text) != n && len(unquotePrompt(part.Text)) != n {
					h.ambiguous = true
					return nil
				}
				h.partIndex = (h.partIndex + 1) % len(layout)
				if h.partIndex == 0 {
					h.id = ""
				}
			}
		}
		if h.text.Len()+len(part.Text) > 16<<20 {
			return ErrProtocol
		}
		h.text.WriteString(part.Text)
	case "tool_call":
		h.flush()
		if !h.user {
			h.ambiguous = true
			return nil
		}
		h.order = append(h.order, "tool:"+u.ToolCallID)
		if name, ok := strings.CutPrefix(u.Name, prefix); ok {
			if args, err := canonical(u.RawInput, true); err == nil {
				h.items = append(h.items, provider.ToolCall{ID: u.ToolCallID, Name: name, Arguments: args})
			}
		}
	}
	return nil
}

// Adopt rejects pending attempts because ACP replay cannot prove completion.
func (p *Provider) Adopt(ctx context.Context, id string, ack provider.Adoption) (provider.Result, error) {
	return p.sessions.Adopt(ctx, id, ack, nil)
}
