// Package turn connects one native turn to its application's handlers.
// The adapter owns the protocol loop and must interrupt it on any bridge error.
package turn

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
	"github.com/acentricai/projects/core/internal/provider/internal/media"
)

// Bridge lives for one Run. Native tool callbacks may arrive concurrently.
type Bridge struct {
	events   hash.Hash
	handlers provider.Handlers
	allowed  map[string]bool

	mu          sync.Mutex // serializes event delivery, never application tool execution
	seen        map[string]bool
	failed      error
	runID       string
	started     time.Time
	sequence    uint64
	pending     atomic.Int64
	lastMessage string
}

// These accessors can be called from OnEvent, which already holds mu.
func (b *Bridge) StartedAt() time.Time  { return b.started }
func (b *Bridge) RunID() string         { return b.runID }
func (b *Bridge) PendingToolCalls() int { return int(b.pending.Load()) }

func validateRequest(r adapter.Request) error {
	for _, v := range []string{r.AccountID, r.SessionID, r.Model, r.Input} {
		if strings.TrimSpace(v) == "" || !utf8.ValidString(v) {
			return fmt.Errorf("%w: account, session, model and input must be nonblank UTF-8", provider.ErrInvalidRequest)
		}
	}
	if !utf8.ValidString(r.Instructions) || !utf8.ValidString(r.RunID) {
		return fmt.Errorf("%w: invalid UTF-8", provider.ErrInvalidRequest)
	}
	if _, err := r.Layout.Split(r.Input, r.Images); err != nil {
		return err
	}
	return media.Validate(r.Images)
}

func New(r adapter.Request, handlers provider.Handlers) (*Bridge, error) {
	if err := validateRequest(r); err != nil {
		return nil, err
	}
	if r.RunID == "" {
		r.RunID = rand.Text()
	}
	tools := r.Tools
	if len(tools) > 0 && handlers.OnToolCall == nil {
		return nil, fmt.Errorf("%w: declared tools require OnToolCall", provider.ErrInvalidRequest)
	}
	allowed, err := ValidateTools(tools)
	if err != nil {
		return nil, err
	}
	events := sha256.New()
	if err := hashEvent(events, provider.Event{RunID: r.RunID, Item: r.UserMessage()}); err != nil {
		return nil, err
	}
	return &Bridge{events: events, started: time.Now().UTC(), runID: r.RunID, handlers: handlers, allowed: allowed, seen: make(map[string]bool)}, nil
}

// ValidateTools checks declarations independently of any running tool handlers.
func ValidateTools(tools []provider.Tool) (map[string]bool, error) {
	allowed := make(map[string]bool)
	for _, tool := range tools {
		var schema struct{ Type string }
		if tool.Name == "" || allowed[tool.Name] || !utf8.ValidString(tool.Description) || !utf8.Valid(tool.InputSchema) || json.Unmarshal(tool.InputSchema, &schema) != nil || schema.Type != "object" {
			return nil, fmt.Errorf("%w: invalid or duplicate tool %q", provider.ErrInvalidRequest, tool.Name)
		}
		allowed[tool.Name] = true
	}
	return allowed, nil
}

func object(raw json.RawMessage) bool {
	v := bytes.TrimSpace(raw)
	return len(v) > 0 && v[0] == '{' && json.Valid(v)
}

func (b *Bridge) emit(ctx context.Context, item provider.Item) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failed != nil {
		return b.failed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	switch c := item.(type) {
	case provider.ToolCall:
		if c.ID == "" || b.seen[c.ID] || !b.allowed[c.Name] || !object(c.Arguments) {
			b.failed = fmt.Errorf("%w: invalid, duplicate or undeclared tool call", provider.ErrProtocol)
			return b.failed
		}
		b.seen[c.ID] = true
		b.pending.Add(1)
		b.lastMessage = ""
	case provider.ToolFinished:
		defer b.pending.Add(-1)
		b.lastMessage = ""
	case provider.SteerMessage:
		b.lastMessage = ""
	case provider.AssistantMessage:
		if c.Text == "" {
			b.failed = provider.ErrProtocol
			return b.failed
		}
		b.lastMessage = c.Text
	}
	b.sequence++
	event := provider.Event{RunID: b.runID, Sequence: b.sequence, Item: item}
	// Hash before handing mutable tool arguments to application code.
	b.failed = hashEvent(b.events, event)
	if b.failed == nil && b.handlers.OnEvent != nil {
		b.failed = b.handlers.OnEvent(ctx, event)
	}
	return b.failed
}

// Finish runs before the native checkpoint is committed. Every successful
// result points at a completed, acknowledged final message, even without a sink.
func (b *Bridge) Finish(ctx context.Context, res provider.Result) (provider.Result, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failed != nil {
		return provider.Result{}, b.failed
	}
	if err := ctx.Err(); err != nil {
		return provider.Result{}, err
	}
	if b.pending.Load() != 0 || res.Text == "" || res.Text != b.lastMessage {
		return provider.Result{}, fmt.Errorf("%w: missing or inconsistent final answer", provider.ErrProtocol)
	}
	res.RunID = b.runID
	res.FinalSequence = b.sequence
	return res, nil
}

// Compaction shares the callback lock with conversation events but never
// contributes to their sequence, final answer or history digest.
func (b *Bridge) Compaction(ctx context.Context, u provider.CompactionUpdate) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failed != nil {
		return b.failed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.handlers.OnCompaction != nil {
		b.failed = b.handlers.OnCompaction(ctx, u)
	}
	return b.failed
}

func (b *Bridge) Steered(ctx context.Context, m provider.SteerMessage) error {
	return b.emit(ctx, m)
}

func (b *Bridge) Message(ctx context.Context, text string) error {
	return b.emit(ctx, provider.AssistantMessage{Text: text})
}

// Call returns the only outcome the adapter may forward to the runtime.
// A failed acknowledgment prevents delivery, even if the tool already ran.
func (b *Bridge) Call(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
	execute, err := b.Begin(ctx, c)
	if err != nil {
		return provider.ToolResult{}, err
	}
	return execute()
}

// Begin acknowledges calls in arrival order. Invoke the returned function once,
// on a separate goroutine when the runtime supports parallel calls.
func (b *Bridge) Begin(ctx context.Context, c provider.ToolCall) (func() (provider.ToolResult, error), error) {
	event := c
	event.Arguments = bytes.Clone(c.Arguments)
	if err := b.emit(ctx, event); err != nil {
		return nil, err
	}
	return func() (provider.ToolResult, error) { return b.execute(ctx, c) }, nil
}

func (b *Bridge) execute(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
	b.mu.Lock()
	failed := b.failed
	b.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return provider.ToolResult{}, err
	}
	if failed != nil {
		return provider.ToolResult{}, failed
	}
	result, err := b.handlers.OnToolCall(ctx, c)
	if err == nil && !utf8.ValidString(result.Text) {
		err = fmt.Errorf("%w: tool output must be UTF-8", provider.ErrInvalidRequest)
	}
	if err == nil {
		err = media.Validate(result.Images)
	}
	if err != nil {
		b.mu.Lock()
		if b.failed == nil {
			b.failed = err
		}
		b.mu.Unlock()
		return provider.ToolResult{}, err
	}
	result.Images = media.Clone(result.Images)
	finished := provider.ToolFinished{
		CallID:      c.ID,
		Result:      provider.ToolResult{Text: result.Text, IsError: result.IsError},
		ImageDigest: provider.DigestImages(result.Images),
	}
	if err := b.emit(ctx, finished); err != nil {
		return provider.ToolResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return provider.ToolResult{}, err
	}
	return result, nil
}
