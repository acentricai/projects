package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
	"github.com/acentricai/projects/core/internal/provider/internal/contextusage"
	"github.com/acentricai/projects/core/internal/provider/internal/turn"
)

type counts struct{ InputTokens, CachedInputTokens, OutputTokens *int64 }

func delta(now, prior *int64, first bool) *int64 {
	if now == nil || *now < 0 || (!first && (prior == nil || *now < *prior)) {
		return nil
	}
	n := *now
	if !first {
		n -= *prior
	}
	return &n
}

func (c *counts) usage(prior *counts) *provider.Usage {
	if c == nil {
		return nil
	}
	first := prior == nil
	if first {
		prior = &counts{}
	}
	return &provider.Usage{
		InputTokens:       delta(c.InputTokens, prior.InputTokens, first),
		CachedInputTokens: delta(c.CachedInputTokens, prior.CachedInputTokens, first),
		OutputTokens:      delta(c.OutputTokens, prior.OutputTokens, first),
	}
}

type nativeTurn struct {
	ID, Status string
	Error      *struct {
		CodexErrorInfo json.RawMessage
		Message        string // Private. Only compare it.
	}
}

func (t nativeTurn) failure() error {
	var code string
	if t.Error != nil {
		_ = json.Unmarshal(t.Error.CodexErrorInfo, &code)
	}
	switch code {
	case "unauthorized":
		return provider.ErrLogin
	case "modelNotFound":
		return provider.ErrModel
	case "badRequest":
		return provider.ErrInvalidRequest
	case "usageLimitExceeded":
		return &provider.LimitError{Kind: provider.UsageLimit}
	case "rateLimitExceeded":
		return &provider.LimitError{Kind: provider.RateLimit}
	case "apiKeySpendLimitExceeded", "projectSpendLimitExceeded", "organizationSpendLimitExceeded", "gatewaySpendLimitExceeded":
		return &provider.LimitError{Kind: provider.SpendLimitReached}
	case "other":
		// The login could not be renewed. A revoked one is unauthorized instead.
		if m := t.Error.Message; strings.HasPrefix(m, "Failed to refresh token: ") || strings.HasSuffix(m, "/oauth/token)") {
			return provider.ErrLoginServer
		}
	case "contextWindowExceeded":
		return fmt.Errorf("codex: %s", code)
	}
	return errors.New("codex: native turn failed")
}

type event struct {
	ThreadSettings struct{ Model, Effort string }
	TurnID         string
	Turn           nativeTurn
	Item           struct {
		Type, Text, Phase, ClientID string
		Content                     json.RawMessage
	}
	TokenUsage struct {
		Total                    *counts
		Last, ModelContextWindow json.RawMessage
	}
	Tool, CallID, Namespace string
	Arguments               json.RawMessage
}

func (e event) context(basis provider.ContextBasis, limit int64) *provider.ContextUsage {
	var last struct{ TotalTokens json.RawMessage }
	if json.Unmarshal(e.TokenUsage.Last, &last) != nil {
		return nil
	}
	var threshold json.RawMessage
	if limit > 0 {
		threshold, _ = json.Marshal(limit)
	}
	return contextusage.Snapshot(basis, last.TotalTokens, e.TokenUsage.ModelContextWindow, threshold)
}

type reply struct {
	id     json.RawMessage
	output provider.ToolResult
	err    error
}

func (p *Provider) runTurn(parent context.Context, s *session, r adapter.Request, binding *binding, b *turn.Bridge) (result provider.Result, err error) {
	ctx, cancel := context.WithCancel(parent)
	// Cancel a waiting event handler even if the reader dies while this
	// goroutine is inside the application.
	go func() {
		select {
		case <-s.srv.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	defer func() {
		if errors.Is(err, context.Canceled) && parent.Err() == nil {
			select {
			case <-s.srv.done:
				err = ErrWorkerLost
			default:
			}
		}
	}()
	events, detach := s.srv.subscribe(s.id)
	defer detach()
	var start struct{ Turn nativeTurn }
	var wg sync.WaitGroup
	finished := false
	var total *counts
	defer func() {
		cancel()
		if !finished && start.Turn.ID != "" {
			s.srv.cleanup("turn/interrupt", s.id, start.Turn.ID)
		}
		wg.Wait()
		result.Usage = total.usage(s.total)
		// Missing measurements break the baseline for the following turn.
		if total == nil {
			s.total = &counts{}
		} else {
			s.total = total
		}
	}()
	// Every run asks for standard speed. An account default must not change it.
	params := obj{"threadId": s.id, "clientUserMessageId": binding.PromptID, "input": userInput(r.Input, r.Images, r.Layout), "serviceTierForTurn": "default"}
	// Effort sticks to warm threads. Always send the explicit baseline.
	for _, m := range executionModels {
		if m.name == r.Model {
			params["effort"] = m.effort
			break
		}
	}
	if r.Settings.Persistent {
		params["effort"] = "persistent"
	} else if r.Settings.Reasoning != "" {
		params["effort"] = r.Settings.Reasoning
	}
	err = s.srv.call(ctx, "turn/start", params, &start)
	if err != nil {
		return result, err
	}
	if start.Turn.ID == "" {
		return result, ErrProtocol
	}

	s.turnID = start.Turn.ID
	attempt, disable := p.enableSteering(ctx, r.SessionID, s, binding)
	defer func() {
		disable()
		if err != nil {
			cancel()
		}
		if closeErr := attempt.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}()
	initialSeen := false
	replies := make(chan reply)
	pending := map[string]bool{}
	for {
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-s.srv.done:
			return result, ErrWorkerLost
		case r := <-replies:
			if r.err != nil {
				return result, r.err
			}
			delete(pending, string(r.id))
			var content []obj
			if r.output.Text != "" || len(r.output.Images) == 0 {
				content = append(content, obj{"type": "inputText", "text": r.output.Text})
			}
			for _, im := range r.output.Images {
				content = append(content, obj{"type": "inputImage", "imageUrl": imageURL(im)})
			}
			answer := obj{"success": !r.output.IsError, "contentItems": content}
			if err := s.srv.write(ctx, obj{"id": r.id, "result": answer}); err != nil {
				return result, err
			}
		case packet := <-events:
			if err := ctx.Err(); err != nil {
				return result, err
			}
			var e event
			if json.Unmarshal(packet.Params, &e) != nil {
				return result, ErrProtocol
			}
			if packet.Method == "thread/settings/updated" {
				if e.ThreadSettings.Model == r.Model {
					result.EffectiveSettings = effortReceipt(e.ThreadSettings.Effort)
				}
				continue
			}
			if packet.Method == "thread/closed" {
				return result, ErrSessionLost
			}
			if packet.Method == "turn/started" {
				continue
			}
			if packet.Method == "turn/completed" {
				e.TurnID = e.Turn.ID
			}
			// A resumed thread can replay its previous cumulative snapshot after
			// subscription. The committed on-disk baseline already includes it.
			if packet.Method == "thread/tokenUsage/updated" && e.TurnID != start.Turn.ID {
				continue
			}
			if e.TurnID == "" || e.TurnID != start.Turn.ID {
				return result, ErrProtocol
			}
			if e.Item.Type == "contextCompaction" && (packet.Method == "item/started" || packet.Method == "item/completed") {
				stage := provider.CompactionStarted
				if packet.Method == "item/completed" {
					stage = provider.CompactionCompleted
					result.Context = nil
				}
				if err := b.Compaction(ctx, provider.CompactionUpdate{Stage: stage}); err != nil {
					return result, err
				}
				continue
			}
			switch packet.Method {
			case "thread/tokenUsage/updated":
				total = e.TokenUsage.Total
				// Only the latest measurement describes occupancy after a
				// continuation or compaction. Never add it to earlier readings.
				result.Context = e.context(provider.ContextLastResponse, binding.AutoCompactAt)
			case "item/completed":
				if e.Item.Type == "userMessage" {
					if e.Item.ClientID == binding.PromptID && !initialSeen {
						if binding.PromptImages != "" || len(binding.PromptLayout) > 0 {
							m, layout, ok := userMessage(e.Item.Content)
							if !ok || !slices.Equal(layout, binding.PromptLayout) || m.Text != r.Input || m.ImageDigest != binding.PromptImages {
								return result, ErrProtocol
							}
						}
						initialSeen = true
						continue
					}
					user, layout, ok := userMessage(e.Item.Content)
					if !ok {
						return result, ErrProtocol
					}
					m, err := attempt.Record(e.Item.ClientID, user.Text, user.ImageDigest, layout)
					if err != nil {
						return result, err
					}
					if err := b.Steered(ctx, m); err != nil {
						return result, err
					}
					result.Text = ""
				}
				if e.Item.Type == "agentMessage" && e.Item.Text != "" {
					if err := b.Message(ctx, e.Item.Text); err != nil {
						return result, err
					}
					if e.Item.Phase != "commentary" {
						result.Text = e.Item.Text
					}
				}
			case "item/tool/call":
				id := packet.ID
				if len(id) == 0 || string(id) == "null" || pending[string(id)] || e.Namespace != "" {
					return result, ErrProtocol
				}
				execute, err := b.Begin(ctx, provider.ToolCall{ID: e.CallID, Name: e.Tool, Arguments: e.Arguments})
				if err != nil {
					return result, err
				}
				pending[string(id)] = true
				wg.Go(func() {
					output, err := execute()
					select {
					case replies <- reply{id, output, err}:
					case <-ctx.Done():
					}
				})
			case "turn/completed":
				finished = true
				if e.Turn.Status == "interrupted" {
					return result, context.Canceled
				}
				if e.Turn.Status == "failed" {
					return result, e.Turn.failure()
				}
				if len(pending) != 0 || e.Turn.Status != "completed" {
					return result, ErrProtocol
				}
				return result, nil
			}
		}
	}
}

func effortReceipt(effort string) *provider.EffectiveSettings {
	if effort == "persistent" {
		return &provider.EffectiveSettings{Persistent: new(true)}
	}
	level := provider.Reasoning(effort)
	if effort == "" || level == provider.ReasoningDefault || (provider.Settings{Reasoning: level}).Validate() != nil {
		return nil
	}
	return &provider.EffectiveSettings{Reasoning: level, Persistent: new(false)}
}
