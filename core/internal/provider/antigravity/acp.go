package antigravity

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
	"github.com/acentricai/projects/core/internal/provider/internal/contextusage"
	"github.com/acentricai/projects/core/internal/provider/internal/session"
	"github.com/acentricai/projects/core/internal/provider/internal/turn"
	"github.com/acentricai/projects/core/internal/provider/internal/worker"
)

type obj = map[string]any
type client struct {
	ctx     context.Context
	fail    context.CancelCauseFunc
	mu      sync.Mutex
	send    *json.Encoder
	lines   *bufio.Scanner
	seq     int
	active  atomic.Pointer[string]
	tools   *tools
	notify  func(update) error
	prompts *promptGroup
	images  bool
}

type option struct {
	ID, Category, Type, Description string
	CurrentValue, DefaultValue      any
	Options                         []choice
}
type setup struct {
	SessionID     string
	ConfigOptions []option
}
type counts struct{ InputTokens, OutputTokens, CachedReadTokens, CachedWriteTokens *int64 }

func (u *counts) usage() *provider.Usage {
	if u == nil {
		return nil
	}
	v := &provider.Usage{OutputTokens: u.OutputTokens, CachedInputTokens: u.CachedReadTokens, CacheWriteTokens: u.CachedWriteTokens}
	if u.InputTokens != nil {
		input := *u.InputTokens
		if u.CachedReadTokens != nil {
			input += *u.CachedReadTokens
		}
		if u.CachedWriteTokens != nil {
			input += *u.CachedWriteTokens
		}
		v.InputTokens = &input
	}
	return v
}

type update struct {
	SessionUpdate, MessageID, ToolCallID, Name, Status, CompactionID string
	Content, RawInput, Used, Size                                    json.RawMessage
	Meta                                                             struct{ Antigravity struct{ TurnUsage *counts } } `json:"_meta"`
}

func (p *Provider) withClient(parent context.Context, declarations []provider.Tool, bridge *turn.Bridge, fn func(*client, bool) error) (err error) {
	data, err := os.ReadFile(filepath.Join(p.work, ".agents", "agents", "projects.md"))
	if err != nil || string(data) != agent {
		return ErrIsolation
	}
	ctx, fail := context.WithCancelCause(parent)
	defer fail(nil)
	cmd := exec.Command(p.binary, "acp", "--disable-telemetry", "--include-default-customizations=false", "--agent", "projects")
	cmd.Dir, cmd.Env = p.work, p.env
	in, out, err := worker.Start(cmd)
	if err != nil {
		return err
	}
	defer in.Close()
	defer out.Close()
	c := &client{ctx: ctx, fail: fail, send: json.NewEncoder(in), lines: bufio.NewScanner(out)}
	c.lines.Buffer(nil, 32<<20)
	done := make(chan struct{})
	go func() {
		_ = in.Wait()
		fail(ErrWorkerLost)
		close(done)
	}()
	// Cancellation must interrupt ACP before any pending HTTP handler returns
	// an error, or the CLI can feed that transport error to the model.
	stopped := make(chan struct{})
	interrupt := context.AfterFunc(ctx, func() {
		defer close(stopped)
		timer := time.AfterFunc(time.Second, func() { _ = cmd.Process.Kill() })
		defer timer.Stop()
		if id := c.active.Load(); id != nil {
			_ = c.write(obj{"method": "session/cancel", "params": obj{"sessionId": *id}})
			<-done
		} else {
			_ = cmd.Process.Kill()
		}
	})
	defer func() {
		if cause := context.Cause(ctx); cause != nil {
			err = cause
		}
		if !interrupt() {
			<-stopped
		}
		_ = cmd.Process.Kill()
		<-done
		if c.tools != nil {
			c.tools.close()
		}
	}()
	if len(declarations) > 0 {
		c.tools, err = p.startTools(c, bridge, declarations, done)
		if err != nil {
			return err
		}
	}
	var init struct {
		ProtocolVersion   int
		AgentInfo         struct{ Version string }
		AgentCapabilities struct {
			LoadSession         bool
			PromptCapabilities  struct{ Image bool }
			McpCapabilities     struct{ HTTP bool }
			SessionCapabilities struct{ Fork json.RawMessage }
		}
	}
	err = c.call("initialize", obj{
		"protocolVersion": 1, "clientInfo": obj{"name": "projects", "version": "1"},
		"clientCapabilities": obj{"session": obj{
			"configOptions": obj{"boolean": obj{}}, "compaction": obj{},
		}},
	}, &init)
	if err != nil {
		return err
	}
	caps := init.AgentCapabilities
	c.images = caps.PromptCapabilities.Image
	if init.ProtocolVersion != 1 || init.AgentInfo.Version != p.version || !caps.LoadSession || (c.tools != nil && !caps.McpCapabilities.HTTP) {
		return ErrVersion
	}
	return fn(c, len(caps.SessionCapabilities.Fork) > 0 && string(caps.SessionCapabilities.Fork) != "null")
}

func (p *Provider) execute(parent context.Context, r adapter.Request, b session.Checkpoint, bridge *turn.Bridge, begin *session.Begin) (next session.Checkpoint, res provider.Result, err error) {
	err = p.withClient(parent, r.Tools, bridge, func(c *client, canFork bool) error {
		if len(r.Images) > 0 && !c.images {
			return provider.ErrUnsupported
		}
		var e error
		next, res, e = c.execute(p, r, b, bridge, begin, canFork)
		return e
	})
	return next, res, err
}

func (c *client) execute(p *Provider, r adapter.Request, b session.Checkpoint, bridge *turn.Bridge, begin *session.Begin, canFork bool) (next session.Checkpoint, res provider.Result, err error) {
	params := obj{"cwd": p.work, "mcpServers": []any{}}
	meta := obj{"systemPrompt": obj{"append": r.Instructions}}
	if c.tools != nil {
		params["mcpServers"] = []any{c.tools.registration()}
		meta["eagerMcpServers"] = []string{"app"}
	}
	params["_meta"] = obj{"antigravity": meta}
	if bridge == nil {
		if !canFork {
			return next, res, ErrSessionLost
		}
		params["sessionId"] = b.Session
		params["_meta"] = obj{"jetbrains": obj{"air": obj{"fork": obj{"version": 1, "messageId": b.Last}}}}
		var f setup
		if err = c.call("session/fork", params, &f); err != nil {
			return next, res, err
		}
		if f.SessionID == "" || f.SessionID == b.Session {
			return next, res, ErrSessionLost
		}
		b.Session = f.SessionID
		if err = c.closeSession(b.Session); err != nil {
			return next, res, err
		}
		delete(params, "_meta")
	}
	method := "session/new"
	var s setup
	var tail string
	if b.Session != "" {
		method = "session/load"
		params["sessionId"] = b.Session
		// Check the actual replay tail, including on fork. Never expose replay
		// items to application handlers or silently accept an untruncated fork.
		c.notify = func(u update) error {
			switch u.SessionUpdate {
			case "agent_message_chunk":
				tail = u.MessageID
			case "user_message_chunk", "tool_call":
				tail = ""
			}
			return nil
		}
	}
	err = c.call(method, params, &s)
	c.notify = nil
	if err != nil {
		return next, res, err
	}
	if b.Session != "" {
		if tail != b.Last || (s.SessionID != "" && s.SessionID != b.Session) {
			return next, res, ErrSessionLost
		}
		s.SessionID = b.Session
	}
	if s.SessionID == "" {
		return next, res, ErrProtocol
	}
	if bridge != nil {
		if err = c.configure(&s, r.Model, &r.Settings); err != nil {
			return next, res, err
		}
		if err = begin.Start(s.SessionID, session.Digest(session.Prompt(r))); err != nil {
			return next, res, err
		}
		next, res, err = c.prompt(p, s.SessionID, b.Last, session.Prompt(r), r.Images, session.PromptLayout(r), bridge, begin)
		if err == nil && r.ConfigRevision != 0 {
			res.EffectiveSettings = s.effective()
		}
		return next, res, err
	} else {
		next = b
	}
	err = c.closeSession(s.SessionID)
	return next, res, err
}

func (c *client) closeSession(id string) error {
	timeout := time.AfterFunc(5*time.Second, func() { c.fail(ErrWorkerLost) })
	defer timeout.Stop()
	return c.call("session/close", obj{"sessionId": id}, nil)
}

func (c *client) write(msg obj) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	msg["jsonrpc"] = "2.0"
	return c.send.Encode(msg)
}

// Setup RPCs run serially. During prompt execution this single reader drains
// all overlapping prompt replies, notifications and permission requests.
func (c *client) call(method string, params obj, result any) error {
	if err := context.Cause(c.ctx); err != nil {
		return err
	}
	c.seq++
	if err := c.write(obj{"id": c.seq, "method": method, "params": params}); err != nil {
		return ErrWorkerLost
	}
	group := c.prompts
	if group != nil {
		group.start(c.seq)
	}
	for c.lines.Scan() {
		var m struct {
			ID, Params, Result json.RawMessage
			Method             string
			Error              *struct{ Code int }
		}
		if json.Unmarshal(c.lines.Bytes(), &m) != nil {
			return fmt.Errorf("ACP %s: %w", method, ErrProtocol)
		}
		if m.Method != "" {
			switch {
			case m.Method == "session/update" && c.notify != nil:
				var v struct {
					SessionID string
					Update    update
				}
				if json.Unmarshal(m.Params, &v) != nil || v.SessionID != params["sessionId"] {
					return fmt.Errorf("ACP %s: %w", method, ErrProtocol)
				}
				if err := c.notify(v.Update); err != nil {
					return err
				}
			case m.Method == "session/request_permission":
				if method != "session/prompt" || c.tools == nil {
					return ErrIsolation
				}
				if err := c.tools.permission(m.ID, m.Params, params["sessionId"].(string)); err != nil {
					return err
				}
			case len(m.ID) > 0:
				if err := c.write(obj{"id": m.ID, "error": obj{"code": -32601, "message": "unsupported"}}); err != nil {
					return ErrWorkerLost
				}
			}
			continue
		}
		var id int
		if json.Unmarshal(m.ID, &id) != nil || group == nil && id != c.seq {
			return fmt.Errorf("ACP %s: %w", method, ErrProtocol)
		}
		if m.Error != nil {
			switch m.Error.Code {
			case -32000:
				// The same for a revoked login and for one that could not be renewed.
				// The next runtime finds out, see readAccount.
				return provider.ErrLoginRefused
			case -32002:
				return ErrSessionLost
			}
			return fmt.Errorf("antigravity: %s failed (%d)", method, m.Error.Code)
		}
		if group != nil {
			done, err := group.reply(id, m.Result)
			if err != nil {
				return err
			}
			if !done {
				continue
			}
			c.seq = group.last
			return nil
		}
		if result != nil && json.Unmarshal(m.Result, result) != nil {
			return fmt.Errorf("ACP %s: %w", method, ErrProtocol)
		}
		return nil
	}
	return ErrWorkerLost
}

// ACP returns a complete replacement set of selectors after every change.
// Always pick the model first, then check the final values before prompting.
func (c *client) configure(s *setup, model string, settings *provider.Settings) error {
	type target struct{ id, want string }
	choices := []target{{"model", model}}

	// Probe only the model. On dispatch also override any paid speed default.
	if settings != nil {
		choices = append(choices, target{"thought_level", string(settings.Reasoning)}, target{"speed", "standard"})
	}
	for range len(choices) + 1 {
		var change obj
		for _, v := range choices {
			if v.want == "" {
				continue
			}
			var o option
			for _, candidate := range s.ConfigOptions {
				if candidate.category() == v.id {
					o = candidate
					break
				}
			}
			if o.ID == "" && v.id == "speed" {
				continue
			}
			var value any = v.want
			if o.Type == "boolean" && v.id == "speed" {
				value = false
			}
			if o.Type == "boolean" && v.id != "speed" || o.Type != "boolean" && o.Type != "select" {
				if v.id == "model" {
					return ErrModel
				}
				return provider.ErrUnsupported
			}
			if o.Type != "boolean" {
				found := false
				for _, item := range flatten(o.Options) {
					if item.Value == v.want {
						found = true
						break
					}
				}
				if !found {
					if v.id == "model" {
						return ErrModel
					}
					return provider.ErrUnsupported
				}
			}
			if o.CurrentValue == value {
				continue
			}
			change = obj{"sessionId": s.SessionID, "configId": o.ID, "value": value}
			if o.Type == "boolean" {
				change["type"] = "boolean"
			}
			break
		}
		if change == nil {
			return nil
		}
		var reply setup
		if err := c.call("session/set_config_option", change, &reply); err != nil {
			return err
		}
		s.ConfigOptions = reply.ConfigOptions
	}
	return ErrModel
}

// Only selectors actually reported by the final ACP configuration are evidence.
func (s setup) effective() *provider.EffectiveSettings {
	var e provider.EffectiveSettings
	for _, o := range s.ConfigOptions {
		v, _ := o.CurrentValue.(string)
		switch o.category() {
		case "thought_level":
			level := provider.Reasoning(v)
			if level != provider.ReasoningDefault && (provider.Settings{Reasoning: level}).Validate() == nil {
				e.Reasoning = level
			}
		}
	}
	if e == (provider.EffectiveSettings{}) {
		return nil
	}
	return &e
}

// A cancelled prompt and its replacement are separate native turns.
// Only report a run counter when every turn supplied it.
func sumUsage(a, b *provider.Usage) *provider.Usage {
	if a == nil || b == nil {
		return nil
	}
	sum := func(x, y *int64) *int64 {
		if x == nil || y == nil {
			return nil
		}
		return new(*x + *y)
	}
	return &provider.Usage{
		InputTokens:       sum(a.InputTokens, b.InputTokens),
		OutputTokens:      sum(a.OutputTokens, b.OutputTokens),
		CachedInputTokens: sum(a.CachedInputTokens, b.CachedInputTokens),
		CacheWriteTokens:  sum(a.CacheWriteTokens, b.CacheWriteTokens),
	}
}

func (c *client) prompt(p *Provider, id, anchor, input string, images []provider.Image, layout provider.InputLayout, b *turn.Bridge, begin *session.Begin) (session.Checkpoint, provider.Result, error) {
	var next session.Checkpoint
	var res provider.Result
	var text strings.Builder
	var message string
	group := &promptGroup{c: c, session: id, begin: begin}
	timeline := timeline{group: group, bridge: b, anchor: anchor, input: input, layout: layout}
	flush := func() {
		if text.Len() == 0 {
			return
		}
		res.Text = text.String()
		text.Reset()
		timeline.order = append(timeline.order, "assistant:"+message)
		timeline.buffered = append(timeline.buffered, res.Text)
	}
	var prior *provider.Usage
	var restarted bool
	group.restart = func(usage *counts) int {
		flush()
		if usage != nil {
			res.Usage = usage.usage()
		}
		if restarted {
			prior = sumUsage(prior, res.Usage)
		} else {
			prior = res.Usage
		}
		restarted = true
		message = ""
		res = provider.Result{}
		return len(timeline.order)
	}
	c.notify = func(u update) error {
		switch u.SessionUpdate {
		case "agent_message_chunk":
			var part struct{ Type, Text string }
			if json.Unmarshal(u.Content, &part) != nil || part.Type != "text" || u.MessageID == "" || text.Len()+len(part.Text) > 16<<20 {
				return fmt.Errorf("invalid text: %w", ErrProtocol)
			}
			if u.MessageID != message {
				flush()
				message = u.MessageID
			}
			text.WriteString(part.Text)
		case "compaction_update":
			return group.compaction(u)
		case "tool_call_update":
			return group.tool(u)
		case "tool_call":
			if err := group.tool(u); err != nil {
				return err
			}
			if c.tools == nil {
				return ErrIsolation
			}
			flush()
			// A tool response requires another model step. Discard any gauge
			// that predates the tool, even if the continuation omits its gauge.
			res.Context = nil
			if err := timeline.publish(c.ctx, p, false); err != nil {
				return err
			}
			timeline.order = append(timeline.order, "tool:"+u.ToolCallID)
			timeline.emitted++
			return c.tools.announce(u.ToolCallID, u.Name, group)
		case "usage_update":
			v := u.Meta.Antigravity.TurnUsage
			if v != nil {
				res.Usage = v.usage()
			}
			// session/load can replay the old gauge before this prompt produces output.
			if message != "" || v != nil {
				res.Context = contextusage.Snapshot(provider.ContextSessionReported, u.Used, u.Size, nil)
			}
		}
		return nil
	}
	c.active.Store(&id)
	c.prompts = group
	err := c.call("session/prompt", promptParams(id, input, images, layout), nil)
	group.stop()
	c.prompts = nil
	c.notify = nil
	if err != nil {
		return next, res, err
	}
	c.active.Store(nil)
	if text.Len() == 0 || c.tools != nil && c.tools.outstanding() {
		return next, res, errors.New("antigravity: incomplete turn")
	}
	flush()
	if group.usage != nil {
		res.Usage = group.usage.usage()
	}
	if restarted {
		res.Usage = sumUsage(prior, res.Usage)
	}
	if err := c.closeSession(id); err != nil {
		return next, res, err
	}
	if err := timeline.publish(c.ctx, p, true); err != nil {
		return next, res, err
	}
	return session.Checkpoint{Session: id, Last: message}, res, nil
}
