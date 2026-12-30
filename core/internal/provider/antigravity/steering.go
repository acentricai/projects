package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
	"github.com/acentricai/projects/core/internal/provider/internal/media"
	"github.com/acentricai/projects/core/internal/provider/internal/session"
	"github.com/acentricai/projects/core/internal/provider/internal/steering"
	"github.com/acentricai/projects/core/internal/provider/internal/turn"
)

type submission struct {
	id, text    string
	layout      provider.InputLayout
	imageDigest provider.ImageDigest
	position    *int   // Exact visible item count when a cancelled prompt stopped.
	afterTool   string // When set, replay must put the steer immediately after this tool.
}

// One reader owns updates and terminal responses. The mutex linearizes
// prompt admission with the last response and tool permission barriers.
type promptGroup struct {
	c            *client
	session      string
	begin        *session.Begin
	attempt      *steering.Attempt
	mu           sync.Mutex
	last         int
	active       map[int]bool
	tools        map[string]bool // true until MCP result ready, false until native completion
	compacting   map[string]bool
	interrupt    *time.Timer       // waiting for the sole active prompt to stop
	restart      func(*counts) int // ACP reader only, returns the visible replay position
	lastTool     string
	handoff      chan struct{} // prior prompt ended while the last MCP result was held
	closed       bool
	queued       *submission
	queuedImages []provider.Image
	sent         []submission
	usage        *counts
}

func (g *promptGroup) start(first int) {
	g.last = first
	g.active = map[int]bool{first: true}
	g.tools = make(map[string]bool)
	g.compacting = make(map[string]bool)
	g.attempt = g.begin.Enable(g.c.ctx, g.submit)
}

func (g *promptGroup) submit(ctx context.Context, id, text string, images []provider.Image, layout provider.InputLayout) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return provider.ErrSteerRejected
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := g.c.ctx.Err(); err != nil {
		return err
	}
	if len(images) > 0 && !g.c.images {
		return errors.Join(provider.ErrSteerRejected, provider.ErrUnsupported)
	}
	// ACP dispatch may outlive Steer. Release the copy as soon as it is written.
	g.queuedImages = media.Clone(images)
	g.queued = &submission{id: id, text: text, layout: layout, imageDigest: provider.DigestImages(images)}
	if g.pendingTools() || len(g.compacting) > 0 {
		return steering.Queued
	}
	// Once an MCP response is released, cancellation could discard a
	// completed effect. Use native steering until ACP closes the tool.
	if len(g.tools) > 0 {
		g.queued.afterTool = g.lastTool
		if err := g.dispatch(); err != nil {
			g.c.fail(err)
			return err
		}
	} else {
		// A concurrent prompt lets the old generation finish. Interrupt
		// only a single, unambiguous inference and drain its reply first.
		if len(g.active) != 1 || !g.active[g.last] {
			g.c.fail(provider.ErrSteerUncertain)
			return provider.ErrSteerUncertain
		}
		if err := g.c.write(obj{"method": "session/cancel", "params": obj{"sessionId": g.session}}); err != nil {
			g.c.fail(ErrWorkerLost)
			return ErrWorkerLost
		}
		g.interrupt = time.AfterFunc(5*time.Second, func() { g.c.fail(provider.ErrSteerUncertain) })
	}
	return steering.Queued
}

func (g *promptGroup) stop() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
	if g.interrupt != nil {
		g.interrupt.Stop()
	}
}

func (g *promptGroup) pendingTools() bool {
	for _, pending := range g.tools {
		if pending {
			return true
		}
	}
	return false
}

// ACP compaction progress is optional. Do not interrupt a reported
// compaction. Use native steering once it reaches a terminal state.
func (g *promptGroup) compaction(u update) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if u.CompactionID == "" || u.Status == "" {
		return ErrProtocol
	}
	switch u.Status {
	case "completed", "failed", "cancelled":
		delete(g.compacting, u.CompactionID)
		if len(g.compacting) == 0 && g.queued != nil && g.interrupt == nil && !g.pendingTools() {
			return g.dispatch()
		}
	default:
		g.compacting[u.CompactionID] = true
	}
	return nil
}

func (g *promptGroup) dispatch() error {
	if err := g.c.ctx.Err(); err != nil {
		return err
	}
	g.last++
	g.active[g.last] = true
	if err := g.c.write(obj{"id": g.last, "method": "session/prompt", "params": promptParams(g.session, g.queued.text, g.queuedImages, g.queued.layout)}); err != nil {
		return ErrWorkerLost
	}
	g.sent = append(g.sent, *g.queued)
	g.queued = nil
	g.queuedImages = nil
	return nil
}

func promptParams(session, text string, images []provider.Image, layout provider.InputLayout) obj {
	parts, _ := layout.Split(text, images)
	var blocks []obj
	for _, part := range parts {
		blocks = append(blocks, contentBlocks(quotePrompt(part.Text), part.Images)...)
	}
	return obj{"sessionId": session, "prompt": blocks}
}

// ACP prompts and MCP tool results share the same inline content format.
func contentBlocks(text string, images []provider.Image) []obj {
	var blocks []obj
	if text != "" || len(images) == 0 {
		blocks = append(blocks, obj{"type": "text", "text": text})
	}
	for _, im := range images {
		// encoding/json encodes the bytes as standard base64.
		blocks = append(blocks, obj{"type": "image", "mimeType": im.MIMEType, "data": im.Data})
	}
	return blocks
}

func (g *promptGroup) tool(u update) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if u.SessionUpdate == "tool_call" {
		if g.handoff != nil || g.interrupt != nil {
			return provider.ErrSteerUncertain
		}
		g.tools[u.ToolCallID] = true
		g.lastTool = u.ToolCallID
	} else if u.Status == "completed" || u.Status == "failed" || u.Status == "cancelled" {
		// A terminal update is too late to gate the native continuation.
		if g.tools[u.ToolCallID] && g.queued != nil {
			return provider.ErrSteerUncertain
		}
		delete(g.tools, u.ToolCallID)
	}
	return nil
}

// The HTTP handler runs after permission resolution and ToolFinished, but
// before agy has the result it needs to continue. On the pinned ACP runtime
// a concurrent prompt ends the previous prompt RPC. Wait for that handoff
// here, never on the ACP reader. Only replay can confirm the user message.
func (g *promptGroup) beforeResult(ctx context.Context, id string) error {
	g.mu.Lock()
	if !g.tools[id] || g.closed {
		g.mu.Unlock()
		return ErrProtocol
	}
	g.tools[id] = false
	if g.pendingTools() || g.queued == nil {
		g.mu.Unlock()
		return nil
	}
	if len(g.active) != 1 || !g.active[g.last] {
		g.mu.Unlock()
		return provider.ErrSteerUncertain
	}
	wait := make(chan struct{})
	g.handoff = wait
	g.queued.afterTool = g.lastTool
	var err error
	if len(g.compacting) == 0 {
		err = g.dispatch()
	}
	g.mu.Unlock()
	if err != nil {
		return err
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-wait:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return provider.ErrSteerUncertain
	}
}

func (g *promptGroup) reply(id int, raw json.RawMessage) (bool, error) {
	var reply struct {
		StopReason string
		Usage      *counts
	}
	if json.Unmarshal(raw, &reply) != nil {
		return false, ErrProtocol
	}
	if reply.StopReason != "cancelled" && reply.StopReason != "end_turn" {
		return false, ErrProtocol
	}
	g.mu.Lock()
	if !g.active[id] {
		g.mu.Unlock()
		return false, ErrProtocol
	}
	if g.interrupt != nil {
		defer g.mu.Unlock()
		// Normal completion can win the race with session/cancel. In
		// either case ACP has drained the old prompt before the next one.
		if !g.interrupt.Stop() || id != g.last || len(g.compacting) > 0 {
			return false, provider.ErrSteerUncertain
		}
		g.interrupt = nil
		delete(g.active, id)
		pos := g.restart(reply.Usage)
		g.queued.position = &pos
		return false, g.dispatch()
	}
	if reply.StopReason == "cancelled" {
		g.mu.Unlock()
		return false, context.Canceled
	}
	if g.handoff != nil {
		if id == g.last {
			g.mu.Unlock()
			return false, provider.ErrSteerUncertain
		}
		close(g.handoff)
		g.handoff = nil
	}
	delete(g.active, id)
	// Overlapping prompt usage is cumulative. An early end_turn may have
	// no counters and can even precede the original answer's last chunk.
	if id == g.last {
		g.usage = reply.Usage
	}
	if len(g.active) > 0 {
		g.mu.Unlock()
		return false, nil
	}
	g.closed = true
	unsent := g.queued
	g.mu.Unlock()
	if unsent != nil {
		return true, g.attempt.Reject(unsent.id)
	}
	return true, nil
}

// ACP does not echo user UUIDs. Match exact inputs in anchored replay order.
// Missing steers remain uncertain. Ambiguous extra users invalidate the suffix.
func matchSteers(items []provider.Item, record checkpoint.Record, report *provider.RecoveryReport) bool {
	if len(items) == 0 {
		return false
	}
	head, ok := items[0].(provider.UserMessage)
	if !ok || session.Digest(head.Text) != record.PromptID {
		return false
	}
	receipts := slices.Clone(report.Steers)
	n := 0
	for i, item := range items {
		user, ok := item.(provider.UserMessage)
		if !ok || i == 0 {
			continue
		}
		for n < len(receipts) && receipts[n].State == provider.SteerRejected {
			n++
		}
		if n >= len(receipts) {
			return false
		}
		intent := record.SteerLog[n]
		text, matches := originalPrompt(user.Text, intent.Digest)
		if !matches {
			return false
		}
		// Text-only ACP replay cannot prove an unacknowledged attachment.
		if intent.ImageDigest != "" && intent.Receipt.State != provider.SteerRecorded {
			return false
		}
		receipts[n].State = provider.SteerRecorded
		items[i] = provider.SteerMessage{MessageID: receipts[n].MessageID, Text: text, ImageDigest: intent.ImageDigest}
		n++
	}
	report.Steers = receipts
	return true
}

// Keep the visible order, without storing reasoning or native responses.
// Assistant text after a submission waits for replay to locate the user
// boundary. Resolve it before executing any subsequent application tool.
type timeline struct {
	group         *promptGroup
	bridge        *turn.Bridge
	anchor, input string
	layout        provider.InputLayout
	order         []string
	buffered      []string
	emitted       int
	recorded      []int
}

func (t *timeline) publish(ctx context.Context, p *Provider, terminal bool) error {
	g := t.group
	g.mu.Lock()
	sent := slices.Clone(g.sent)
	g.mu.Unlock()
	if len(sent) > len(t.recorded) || terminal && len(sent) > 0 {
		h := replay{last: t.anchor, anchored: t.anchor == "", multiple: true}
		h.layouts = []provider.InputLayout{t.layout}
		for _, msg := range sent {
			h.layouts = append(h.layouts, msg.layout)
		}
		read := func(c *client, _ bool) error {
			c.notify = h.accept
			var s setup
			err := c.call("session/load", obj{"sessionId": g.session, "cwd": p.work, "mcpServers": []any{}}, &s)
			c.notify = nil
			if err != nil {
				return err
			}
			if s.SessionID != "" && s.SessionID != g.session {
				return ErrIsolation
			}
			return c.closeSession(g.session)
		}
		var err error
		if terminal {
			err = read(g.c, false)
		} else {
			err = p.withClient(ctx, nil, nil, read)
		}
		if err != nil {
			return err
		}
		h.flush()
		if !h.anchored || h.ambiguous || len(h.items) == 0 {
			return provider.ErrSteerUncertain
		}
		var users []string
		for _, item := range h.items {
			if m, ok := item.(provider.UserMessage); ok {
				users = append(users, m.Text)
			}
		}
		if len(users) == 0 || users[0] != quotePrompt(t.input) || len(users) > len(sent)+1 || terminal && len(users) != len(sent)+1 {
			return provider.ErrSteerUncertain
		}
		var visible []string
		var positions []int
		for _, id := range h.order[1:] {
			if id == "user" {
				positions = append(positions, len(visible))
			} else {
				visible = append(visible, id)
			}
		}
		if len(visible) < len(t.order) || !slices.Equal(visible[:len(t.order)], t.order) || terminal && len(visible) != len(t.order) {
			return provider.ErrSteerUncertain
		}
		if len(positions) < len(t.recorded) || !slices.Equal(positions[:len(t.recorded)], t.recorded) {
			return provider.ErrSteerUncertain
		}
		// Verify the interruption or tool boundary before executing a
		// follow-up tool or publishing any buffered assistant messages.
		for i, msg := range sent {
			if msg.position != nil && (i >= len(positions) || positions[i] != *msg.position) {
				return provider.ErrSteerUncertain
			}
			if msg.afterTool != "" && (i >= len(positions) || positions[i] == 0 || visible[positions[i]-1] != "tool:"+msg.afterTool) {
				return provider.ErrSteerUncertain
			}
		}
		for i, at := range positions {
			if users[i+1] != quotePrompt(sent[i].text) || terminal && at == len(t.order) {
				return provider.ErrSteerUncertain
			}
		}
		for i := len(t.recorded); i < len(positions); i++ {
			at := positions[i]
			if at < t.emitted || at > len(t.order) {
				return provider.ErrSteerUncertain
			}
			if err := t.emit(ctx, at); err != nil {
				return err
			}
			m, err := g.attempt.Record(sent[i].id, sent[i].text, sent[i].imageDigest, sent[i].layout)
			if err != nil {
				return err
			}
			if err := t.bridge.Steered(ctx, m); err != nil {
				return err
			}
			t.recorded = append(t.recorded, at)
		}
	}
	return t.emit(ctx, len(t.order))
}

func (t *timeline) emit(ctx context.Context, end int) error {
	for t.emitted < end {
		if len(t.buffered) == 0 {
			return ErrProtocol
		}
		if err := t.bridge.Message(ctx, t.buffered[0]); err != nil {
			return err
		}
		t.buffered = t.buffered[1:]
		t.emitted++
	}
	return nil
}
