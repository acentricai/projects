package antigravity

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/turn"
)

const prefix = "mcp_app_"

// Inline ACP servers can skip permission review. Leave cancellation headroom
// before the CLI turns an expired three-minute MCP call into a model follow-up.
const directLimit = 165 * time.Second

type pending struct {
	group              *promptGroup
	id, name           string
	claimed, permitted bool
	preview            json.RawMessage
	result             *provider.ToolResult
}
type tools struct {
	c           *client
	bridge      *turn.Bridge
	list        []provider.Tool
	host, token string
	server      *http.Server
	done        <-chan struct{}
	jobs        sync.WaitGroup
	mu          sync.Mutex
	queue       []*pending
	seen        map[string]bool
	changed     chan struct{}
	closed      bool
}

func (p *Provider) startTools(c *client, b *turn.Bridge, list []provider.Tool, done <-chan struct{}) (*tools, error) {
	ln, err := p.listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	t := &tools{c: c, bridge: b, list: list, host: ln.Addr().String(), token: rand.Text(), done: done, seen: map[string]bool{}, changed: make(chan struct{})}
	t.server = &http.Server{Handler: t, ReadTimeout: 10 * time.Second, IdleTimeout: 15 * time.Second}
	go func() {
		if err := t.server.Serve(ln); err != nil && err != http.ErrServerClosed {
			c.fail(ErrWorkerLost)
		}
	}()
	return t, nil
}

func (t *tools) close() {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	_ = t.server.Close()
	t.jobs.Wait()
}

func (t *tools) registration() obj {
	return obj{"name": "app", "type": "http", "url": "http://" + t.host + "/mcp", "headers": []any{obj{"name": "Authorization", "value": "Bearer " + t.token}}}
}

func (t *tools) announce(id, name string, group *promptGroup) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if id == "" || t.seen[id] {
		return ErrProtocol
	}
	for _, tool := range t.list {
		if name == prefix+tool.Name {
			t.seen[id] = true
			t.queue = append(t.queue, &pending{id: id, name: tool.Name, group: group})
			close(t.changed)
			t.changed = make(chan struct{})
			return nil
		}
	}
	return ErrIsolation
}

func (t *tools) outstanding() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.queue) != 0
}

func canonical(raw json.RawMessage, preview bool) (json.RawMessage, error) {
	var fields map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if d.Decode(&fields) != nil || fields == nil {
		return nil, ErrProtocol
	}
	if preview {
		delete(fields, "toolSummary")
	}
	return json.Marshal(fields)
}

// Hold the one-time ACP approval until Go has durably acknowledged the
// outcome. No native MCP deadline runs while the permission is pending.
func (t *tools) permission(id, raw json.RawMessage, session string) error {
	var req struct {
		SessionID string
		ToolCall  struct {
			Name, ToolCallID string
			RawInput         json.RawMessage
		}
		Options []struct{ Kind, OptionID string }
	}
	if len(id) == 0 || json.Unmarshal(raw, &req) != nil || req.SessionID != session {
		return ErrIsolation
	}
	option := ""
	for _, o := range req.Options {
		if o.Kind == "allow_once" {
			option = o.OptionID
			break
		}
	}
	if option == "" {
		return ErrIsolation
	}
	allow := func() error {
		return t.c.write(obj{"id": id, "result": obj{"outcome": obj{"outcome": "selected", "optionId": option}}})
	}
	t.mu.Lock()
	var item *pending
	for _, p := range t.queue {
		if p.id == req.ToolCall.ToolCallID && prefix+p.name == req.ToolCall.Name && !p.claimed && !p.permitted {
			item = p
			break
		}
	}
	if item == nil {
		t.mu.Unlock()
		return ErrIsolation
	}
	item.permitted = true
	if len(req.ToolCall.RawInput) == 0 {
		t.mu.Unlock()
		return allow()
	}
	args, err := canonical(req.ToolCall.RawInput, true)
	if err != nil {
		t.mu.Unlock()
		return err
	}
	item.preview = args
	t.mu.Unlock()
	execute, err := t.bridge.Begin(t.c.ctx, provider.ToolCall{ID: item.id, Name: item.name, Arguments: bytes.Clone(args)})
	if err != nil {
		return err
	}
	t.jobs.Go(func() {
		value, err := execute()
		if err != nil {
			t.c.fail(err)
			return
		}
		t.mu.Lock()
		item.result = &value
		t.mu.Unlock()
		if t.c.ctx.Err() == nil && allow() != nil {
			t.c.fail(ErrWorkerLost)
		}
	})
	return nil
}

// ACP and HTTP are independent streams. A direct call can reach loopback
// before the corresponding tool_call notification reaches the ACP reader.
func (t *tools) match(ctx context.Context, name string, args json.RawMessage) (*pending, error) {
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		t.mu.Lock()
		// The HTTP request carries no ACP call ID. Never bind a result to
		// a different preview, or guess between simultaneous direct calls.
		var matched, direct *pending
		var previews, unreviewed int
		for _, item := range t.queue {
			if item.name != name || item.claimed {
				continue
			}
			if item.preview == nil {
				unreviewed++
				direct = item
				continue
			}
			previews++
			if bytes.Equal(args, item.preview) && item.result != nil {
				if matched != nil {
					t.mu.Unlock()
					return nil, ErrIsolation
				}
				matched = item
			}
		}
		if matched == nil && unreviewed > 0 {
			if unreviewed != 1 || previews > 0 {
				t.mu.Unlock()
				return nil, ErrIsolation
			}
			matched = direct
		}
		if matched != nil {
			matched.claimed = true
			t.mu.Unlock()
			return matched, nil
		}
		changed := t.changed
		t.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return nil, ErrIsolation
		}
	}
}

func (t *tools) call(ctx context.Context, name string, raw json.RawMessage) (provider.ToolResult, error) {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	args, err := canonical(raw, false)
	if err != nil {
		return provider.ToolResult{}, err
	}
	item, err := t.match(ctx, name, args)
	if err != nil {
		return provider.ToolResult{}, err
	}
	var result provider.ToolResult
	if item.result != nil {
		result = *item.result
	} else {
		deadline, stop := context.WithTimeoutCause(ctx, directLimit, ErrToolTimeout)
		defer stop()
		cancel := context.AfterFunc(deadline, func() { t.c.fail(context.Cause(deadline)) })
		defer cancel()
		result, err = t.bridge.Call(deadline, provider.ToolCall{ID: item.id, Name: name, Arguments: args})
		if deadline.Err() != nil {
			return result, context.Cause(deadline)
		}
		if err != nil {
			return result, err
		}
	}
	if err := item.group.beforeResult(ctx, item.id); err != nil {
		return result, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for i, p := range t.queue {
		if p == item {
			t.queue = append(t.queue[:i], t.queue[i+1:]...)
			return result, nil
		}
	}
	return result, ErrProtocol
}

func (t *tools) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Values("Authorization")
	if r.Host != t.host || r.URL.Path != "/mcp" || r.Method != "POST" || len(r.Header.Values("Origin")) != 0 || len(auth) != 1 || auth[0] != "Bearer "+t.token {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	var req struct {
		ID     json.RawMessage
		Method string
		Params struct {
			ProtocolVersion, Name string
			Arguments             json.RawMessage
		}
	}
	// Do not dispatch a valid prefix of an oversized or multi-object body.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20))
	if err != nil || json.Unmarshal(body, &req) != nil {
		w.WriteHeader(400)
		return
	}
	if len(req.ID) == 0 {
		w.WriteHeader(202)
		return
	}
	reply := obj{"jsonrpc": "2.0", "id": req.ID}
	switch req.Method {
	case "initialize":
		reply["result"] = obj{"protocolVersion": req.Params.ProtocolVersion, "capabilities": obj{"tools": obj{}}, "serverInfo": obj{"name": "app", "version": "1"}}
	case "ping":
		reply["result"] = obj{}
	case "tools/list":
		var list []obj
		for _, tool := range t.list {
			list = append(list, obj{"name": tool.Name, "description": tool.Description, "inputSchema": tool.InputSchema, "_meta": obj{"antigravity/alwaysLoad": true}})
		}
		reply["result"] = obj{"tools": list}
	case "tools/call":
		t.mu.Lock()
		if t.closed {
			t.mu.Unlock()
			w.WriteHeader(410)
			return
		}
		t.jobs.Add(1)
		t.mu.Unlock()
		defer t.jobs.Done()
		ctx, cancel := context.WithCancel(t.c.ctx)
		defer cancel()
		stop := context.AfterFunc(r.Context(), cancel)
		defer stop()
		result, err := t.call(ctx, req.Params.Name, req.Params.Arguments)
		if err != nil {
			t.c.fail(err)
			<-t.done
			return
		}
		reply["result"] = obj{"content": contentBlocks(result.Text, result.Images), "isError": result.IsError}
	default:
		reply["error"] = obj{"code": -32601, "message": "unsupported method"}
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(reply); err != nil && req.Method == "tools/call" {
		t.c.fail(ErrWorkerLost)
	}
}
