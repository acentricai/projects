package antigravity

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
)

func TestManagedCompaction(t *testing.T) {
	for _, settings := range []provider.CompactionSettings{{CodexAutoCompactAt: 1000}, {ClaudeAutoCompactWindow: 150000}} {
		if err := validateTarget(adapter.Request{Compaction: settings}); !errors.Is(err, provider.ErrInvalidRequest) {
			t.Fatal(settings, err)
		}
	}
}

func fixture(t *testing.T) func() fixtureProvider {
	t.Helper()
	return fixtureWithRuntime(t, provider.RuntimeOptions{})
}

func fixtureWithRuntime(t *testing.T, opts provider.RuntimeOptions) func() fixtureProvider {
	t.Helper()
	home := t.TempDir()
	script := fixtureScript(t, home)
	return func() fixtureProvider {
		return openFixture(t, Options{Profile: provider.Profile{AccountID: "demo", Home: home}, Runtime: opts, BinaryPath: script})
	}
}

func fixtureScript(t *testing.T, home string) string {
	return versionScript(t, home, provider.AntigravityVersion, provider.AntigravityVersion)
}

func versionScript(t *testing.T, home, binary, acp string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(home, "agy")
	src := `#!/bin/sh
if [ "$1" = "--version" ];then echo ` + binary + `;exit;fi
if [ "$*" = "login --status" ];then exit 0;fi
[ "$*" = "acp --disable-telemetry --include-default-customizations=false --agent projects" ] || exit 2
export FAKE_ACP=1 ACP_VERSION=` + acp + ` CALLS="$0.calls"
exec '` + strings.ReplaceAll(exe, "'", "'\\''") + `' -test.run=^TestACPProcess$
`
	if err := os.WriteFile(script, []byte(src), 0700); err != nil {
		t.Fatal(err)
	}
	return script
}

func openFixture(t *testing.T, opts Options) fixtureProvider {
	t.Helper()
	return openVersion(t, opts, provider.AntigravityVersion)
}

func openVersion(t *testing.T, opts Options, version string) fixtureProvider {
	t.Helper()
	p, err := open(t.Context(), opts, version)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return fixtureProvider{adaptertest.Managed{Provider: p}, p.work}
}

type fixtureProvider struct {
	adaptertest.Managed
	work string
}

func fixtureRequest(input string) adapter.Request {
	return adapter.Request{AccountID: "demo", SessionID: "demo", Model: "selected", Input: input, Instructions: "custom",
		Tools: []provider.Tool{{Name: "lookup", Description: "look up", InputSchema: json.RawMessage(`{"type":"object","properties":{"key":{"type":"integer"}}}`)}}}
}

// Run an isolated ACP peer in a child process. It makes actual authenticated
// loopback requests and never starts the signed-in CLI.
func TestACPProcess(t *testing.T) {
	if os.Getenv("FAKE_ACP") != "1" {
		return
	}
	encoder := json.NewEncoder(os.Stdout)
	must := func(ok bool) {
		if !ok {
			os.Exit(10)
		}
	}
	in := bufio.NewScanner(os.Stdin)
	read := func() obj {
		must(in.Scan())
		var m obj
		must(json.Unmarshal(in.Bytes(), &m) == nil)
		return m
	}
	session := "original"
	send := func(v obj) { must(encoder.Encode(v) == nil) }
	update := func(u obj) { send(obj{"method": "session/update", "params": obj{"sessionId": session, "update": u}}) }
	message := func(id, text string) {
		update(obj{"sessionUpdate": "agent_message_chunk", "messageId": id, "content": obj{"type": "text", "text": text}})
	}
	level, fast := "low", true
	options := func(value string) []obj {
		rows := []obj{{"id": "model", "type": "select", "currentValue": value, "options": []obj{{"value": "default"}, {"value": "selected"}}}}
		if value == "selected" {
			rows = append(rows, obj{"id": "thought_level", "type": "select", "currentValue": level, "options": []obj{{"value": "low"}, {"value": "medium"}, {"value": "high"}}}, obj{"id": "speed", "type": "boolean", "currentValue": fast})
		}
		return rows
	}
	var url, token string
	post := func(method string, args obj) obj {
		data, _ := json.Marshal(obj{"jsonrpc": "2.0", "id": 1, "method": method, "params": args})
		req, err := http.NewRequest("POST", url, bytes.NewReader(data))
		must(err == nil)
		req.Header.Set("Authorization", token)
		res, err := http.DefaultClient.Do(req)
		must(err == nil)
		defer res.Body.Close()
		var out struct{ Result obj }
		must(res.StatusCode == 200 && json.NewDecoder(res.Body).Decode(&out) == nil)
		return out.Result
	}
	// One byte for each simulated inference, visible across crashes.
	infer := func() {
		f, err := os.OpenFile(os.Getenv("CALLS"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		must(err == nil)
		_, err = f.WriteString(".")
		must(err == nil && f.Close() == nil)
	}
	var steered string
	for {
		m := read()
		params := m["params"].(map[string]any)
		reply := func(r obj) { send(obj{"id": m["id"], "result": r}) }
		if data, err := os.ReadFile("inspection"); err == nil {
			switch m["method"] {
			case "initialize", "session/close":
			case "session/load":
				must(len(params["mcpServers"].([]any)) == 0 && params["_meta"] == nil)
				session = params["sessionId"].(string)
				if string(data) == "missing" {
					send(obj{"id": m["id"], "error": obj{"code": -32002}})
					continue
				}
				prompt := "crash"
				if string(data) == "handoff" {
					saved, err := os.ReadFile("received")
					must(err == nil)
					prompt = string(saved)
				} else if string(data) != "unanchored" {
					message("step-3", "previous")
				}
				user := obj{"sessionUpdate": "user_message_chunk", "content": obj{"type": "text", "text": prompt}}
				update(user)
				update(obj{"sessionUpdate": "agent_thought_chunk", "content": obj{"type": "text", "text": "private"}})
				update(obj{"sessionUpdate": "tool_call", "toolCallId": "t", "name": "mcp_app_lookup", "rawInput": obj{"key": 1, "toolSummary": "hidden"}})
				// 1.6.5+ omits failed-step text, but keeps tools and usage.
				if string(data) != "failed" {
					message("step-6", "one")
					message("step-6", "two")
				}
				update(obj{"sessionUpdate": "usage_update", "used": 908, "size": 1048576})
				if string(data) == "ambiguous" {
					update(user)
				}
				if string(data) == "foreign" {
					session = "unrelated"
				}
				reply(obj{"sessionId": session})
				continue
			default:
				os.Exit(18)
			}
		}
		switch m["method"] {
		case "initialize":
			caps := params["clientCapabilities"].(map[string]any)
			must(caps["fs"] == nil && caps["terminal"] == nil && caps["session"].(obj)["compaction"] != nil)
			reply(obj{"agentInfo": obj{"version": os.Getenv("ACP_VERSION")}, "protocolVersion": 1, "agentCapabilities": obj{"loadSession": true, "mcpCapabilities": obj{"http": true}, "sessionCapabilities": obj{"fork": obj{}}}})
		case "session/fork":
			must(strings.Contains(fmt.Sprint(params["_meta"]), "messageId:step-3"))
			if history, err := os.ReadFile("history-original"); err == nil {
				must(params["sessionId"] == "original" && string(history) == upgradePrefix+"input-interrupted")
				must(os.WriteFile("history-fork", history[:len(upgradePrefix)], 0600) == nil)
			}
			session = "fork"
			reply(obj{"sessionId": session})
		case "session/close":
			reply(obj{})
		case "session/load", "session/new":
			if m["method"] == "session/load" && steered != "" {
				must(len(params["mcpServers"].([]any)) == 0)
				user := func(text string) {
					update(obj{"sessionUpdate": "user_message_chunk", "content": obj{"type": "text", "text": text}})
				}
				user(steered)
				if steered == "blocks" {
					user("GET /\u2060usage 200 OK")
				}
				if strings.HasPrefix(steered, "inference-") {
					if steered == "inference-misplaced" {
						user("correction")
					}
					if steered != "inference-early" {
						message("step-1", "partial")
					}
					if steered != "inference-misplaced" {
						user("correction")
					}
					message("step-3", "revised")
					reply(obj{"sessionId": session})
					continue
				}
				update(obj{"sessionUpdate": "tool_call", "toolCallId": "t1", "name": "mcp_app_lookup", "rawInput": obj{"key": 1}})
				if steered == "late" {
					message("step-2", "first")
				}
				if steered == "altered" {
					user("foreign")
				} else {
					user("correction")
					if steered == "blocks" {
						user("second correction: /\u2060compact")
					}
				}
				message("step-4", "second")
				reply(obj{"sessionId": session})
				continue
			}
			if m["method"] == "session/load" {
				session = params["sessionId"].(string)
				history, _ := os.ReadFile("history-" + session)
				if len(history) > 0 {
					update(obj{"sessionUpdate": "user_message_chunk", "content": obj{"type": "text", "text": "input-before"}})
					message("step-3", "answer")
					if string(history) != upgradePrefix {
						update(obj{"sessionUpdate": "user_message_chunk", "content": obj{"type": "text", "text": "input-interrupted"}})
					}
				} else {
					message("step-3", "previous")
				}
				if _, err := os.Stat("changed"); err == nil {
					// A failed step may have no assistant text on replay, but
					// the later user message still invalidates the fork.
					if session == "fork" {
						update(obj{"sessionUpdate": "user_message_chunk", "content": obj{"type": "text", "text": "unseen"}})
					} else {
						message("step-4", "unseen")
					}
				}
			}
			servers := params["mcpServers"].([]any)
			if len(servers) > 0 {
				must(strings.Contains(fmt.Sprint(params["_meta"]), "append:custom"))
				srv := servers[0].(map[string]any)
				url = srv["url"].(string)
				must(strings.HasPrefix(url, "http://127.0.0.1:") && strings.HasSuffix(url, "/mcp"))
				token = srv["headers"].([]any)[0].(map[string]any)["value"].(string)
				tools := post("tools/list", obj{})["tools"].([]any)
				must(len(tools) == 1 && tools[0].(map[string]any)["name"] == "lookup")
			}
			reply(obj{"sessionId": session, "configOptions": options("default")})
		case "session/set_config_option":
			switch params["configId"] {
			case "model":
				must(params["value"] == "selected")
			case "thought_level":
				level = params["value"].(string)
			case "speed":
				must(params["type"] == "boolean")
				fast = params["value"].(bool)
			default:
				os.Exit(19)
			}
			reply(obj{"configOptions": options("selected")})
		case "session/prompt":
			infer()
			input := params["prompt"].([]any)[0].(map[string]any)["text"].(string)
			switch input {
			case "input-interrupted", "input-after":
				history, err := os.ReadFile("history-" + session)
				must(err == nil && string(history) == upgradePrefix)
				if input == "input-interrupted" {
					must(session == "original" && os.WriteFile("history-original", append(history, input...), 0600) == nil)
				} else {
					must(session == "fork")
					input = "resume"
				}
			}
			if input == "managed high" {
				must(level == "high" && !fast)
			}
			if input == "managed medium" {
				must(level == "medium" && !fast)
			}
			if strings.HasSuffix(input, "interrupt handoff") {
				must(len(params["prompt"].([]any)) == 1)
				must(os.WriteFile("received", []byte(input), 0600) == nil)
				os.Exit(17)
			}
			if input == "refused" {
				send(obj{"id": m["id"], "error": obj{"code": -32000, "message": "Authentication required"}})
				continue
			}
			if strings.HasPrefix(input, "inference-") {
				if input != "inference-early" {
					message("step-1", "par")
				}
				stop := read()
				must(stop["method"] == "session/cancel" && stop["id"] == nil && stop["params"].(obj)["sessionId"] == session)
				if input == "inference-crash" {
					os.Exit(17)
				}
				reason := "cancelled"
				if input == "inference-finished" {
					reason = "end_turn"
				}
				if input == "inference-early" {
					reply(obj{"stopReason": reason})
				} else {
					// The reader must drain updates already in flight.
					message("step-1", "tial")
					update(obj{"sessionUpdate": "usage_update", "used": 33, "size": 1000})
					reply(obj{"stopReason": reason, "usage": obj{"inputTokens": 10, "cachedReadTokens": 2, "outputTokens": 3}})
				}
				revised := read()
				next := revised["params"].(obj)
				must(revised["method"] == "session/prompt" && revised["id"] != m["id"] && next["sessionId"] == session && next["prompt"].([]any)[0].(obj)["text"] == "correction")
				steered = input
				if input != "inference-empty" {
					message("step-3", "revised")
				}
				if input != "inference-finished" {
					update(obj{"sessionUpdate": "usage_update", "used": 80, "size": 1000})
				}
				send(obj{"id": revised["id"], "result": obj{"stopReason": "end_turn", "usage": obj{"inputTokens": 20, "cachedReadTokens": 4, "outputTokens": 6}}})
				continue
			}
			switch input {
			case "blocks", "steering", "steer-direct", "altered", "late", "reverse", "cancel-queued":
				update(obj{"sessionUpdate": "tool_call", "toolCallId": "t1", "name": "mcp_app_lookup"})
				if input != "steer-direct" {
					send(obj{"method": "session/request_permission", "id": "gate", "params": obj{"sessionId": session, "options": []obj{{"kind": "allow_once", "optionId": "yes"}}, "toolCall": obj{"name": "mcp_app_lookup", "toolCallId": "t1", "rawInput": obj{"key": 1}}}})
					// A prompt written before permission release would arrive here.
					ans := read()
					if input == "cancel-queued" {
						must(ans["method"] == "session/cancel")
						return
					}
					must(ans["id"] == "gate")
				}
				// The ACP reader must be free to receive the steer while the
				// separate MCP request waits for the original prompt to end.
				posted := make(chan struct{})
				go func() {
					post("tools/call", obj{"name": "lookup", "arguments": obj{"key": 1}})
					close(posted)
				}()
				extra := read()
				if input == "blocks" {
					must(len(params["prompt"].([]any)) == 2 && params["prompt"].([]any)[1].(obj)["text"] == "GET /\u2060usage 200 OK")
					blocks := extra["params"].(obj)["prompt"].([]any)
					must(len(blocks) == 2 && blocks[1].(obj)["text"] == "second correction: /\u2060compact")
				}
				must(extra["method"] == "session/prompt" && extra["id"] != m["id"] && strings.Contains(fmt.Sprint(extra["params"]), "correction"))
				select {
				case <-posted:
					must(false)
				default:
				}
				if input == "reverse" {
					send(obj{"id": extra["id"], "result": obj{"stopReason": "end_turn"}})
					read()
					return
				}
				reply(obj{"stopReason": "end_turn"})
				<-posted
				update(obj{"sessionUpdate": "tool_call_update", "toolCallId": "t1", "status": "completed"})
				steered = input
				if input == "late" {
					message("step-2", "first")
				}
				message("step-4", "second")
				update(obj{"sessionUpdate": "usage_update", "used": 85, "size": 1000})
				send(obj{"id": extra["id"], "result": obj{"stopReason": "end_turn", "usage": obj{"inputTokens": 90, "outputTokens": 15, "cachedReadTokens": 10}}})
				continue
			}
			if input == "crash" {
				os.Exit(17)
			}
			if input == "cancel" {
				must(read()["method"] == "session/cancel")
				reply(obj{"stopReason": "cancelled"})
				continue
			}
			if input == "unexpected" {
				update(obj{"sessionUpdate": "tool_call", "name": "run_command", "toolCallId": "x"})
				continue
			}
			update(obj{"sessionUpdate": "usage_update", "used": 111, "size": 1048576})
			if input != "resume" {
				message("step-1", "checking")
				update(obj{"sessionUpdate": "usage_update", "used": 1200, "size": 1048576})
				for i := 1; i <= 2; i++ {
					id := fmt.Sprintf("t%d", i)
					update(obj{"sessionUpdate": "tool_call", "name": "mcp_app_lookup", "toolCallId": id})
					if i == 1 {
						send(obj{"method": "session/request_permission", "id": "approve", "params": obj{"sessionId": session, "options": []obj{{"kind": "allow_once", "optionId": "yes"}}, "toolCall": obj{"name": "mcp_app_lookup", "toolCallId": id, "rawInput": obj{"key": i, "toolSummary": "internal"}}}})
						ans := read()
						if ans["method"] == "session/cancel" {
							reply(obj{"stopReason": "cancelled"})
							break
						}
						must(ans["id"] == "approve" && strings.Contains(fmt.Sprint(ans["result"]), "optionId:yes"))
					}
					result := post("tools/call", obj{"name": "lookup", "arguments": obj{"key": i}})
					must(result["isError"] == (i == 2) && strings.Contains(fmt.Sprint(result["content"]), id))
					update(obj{"sessionUpdate": "tool_call_update", "content": []any{}})
				}
				infer()
			}
			if input == "input-before" {
				must(session == "original" && os.WriteFile("history-original", []byte(upgradePrefix), 0600) == nil)
			}
			message("step-3", "ans")
			message("step-3", "wer")
			if input != "resume" && input != "missing-final" {
				update(obj{"sessionUpdate": "usage_update", "used": 908, "size": 1048576})
			}
			reply(obj{"stopReason": "end_turn", "usage": obj{"inputTokens": 53, "cachedReadTokens": 40, "cachedWriteTokens": 7, "outputTokens": 20, "thoughtTokens": 5}})
		default:
			os.Exit(12)
		}
	}
}

func TestNativeLoop(t *testing.T) {
	start := fixture(t)
	p := start()
	ctx := t.Context()
	var events []string
	h := provider.Handlers{
		OnEvent: func(_ context.Context, e provider.Event) error {
			switch v := e.Item.(type) {
			case provider.AssistantMessage:
				events = append(events, v.Text)
			case provider.ToolCall:
				events = append(events, v.ID)
			case provider.ToolFinished:
				events = append(events, "saved-"+v.CallID)
			}
			return nil
		},
		OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
			if c.ID == "t2" {
				// Only the direct call is timed by the native MCP client.
				deadline, ok := ctx.Deadline()
				if left := time.Until(deadline); !ok || left > 165*time.Second || left < 160*time.Second {
					t.Error("direct deadline", left)
				}
			}
			if c.Name != "lookup" || string(c.Arguments) != fmt.Sprintf(`{"key":%s}`, c.ID[1:]) {
				return provider.ToolResult{}, ErrProtocol
			}
			return provider.ToolResult{Text: c.ID, IsError: c.ID == "t2"}, nil
		},
	}
	r := fixtureRequest("run")
	r.RunID = "attempt"
	r.Model, r.SessionID = "not-there", "invalid"
	if _, err := p.Run(ctx, r, h); !errors.Is(err, provider.ErrModel) || errors.Is(err, provider.ErrSessionLost) {
		t.Fatal(err)
	}
	r.Model, r.SessionID = "selected", "demo"
	res, err := p.Run(ctx, r, h)
	if err != nil {
		t.Fatal(err)
	}
	if res.RunID != "attempt" || res.FinalSequence != 6 || res.Text != "answer" || *res.Usage.InputTokens != 100 || *res.Usage.CachedInputTokens != 40 || res.Usage.CacheWriteTokens == nil || *res.Usage.CacheWriteTokens != 7 || *res.Usage.OutputTokens != 20 {
		t.Fatal(res)
	}
	want := provider.ContextUsage{UsedTokens: 908, WindowTokens: 1048576, Basis: provider.ContextSessionReported}
	if res.Context == nil || *res.Context != want {
		t.Fatalf("context: %+v", res.Context)
	}
	p.Close()
	p = start()
	adaptertest.CheckContext(t, p, r.SessionID, res)
	resumed, err := p.Run(ctx, fixtureRequest("resume"), h)
	if err != nil || resumed.Context != nil {
		t.Fatal("stale context", resumed.Context, err)
	}
	adaptertest.CheckContext(t, p, r.SessionID, resumed)
	if strings.Join(events, ",") != "checking,t1,saved-t1,t2,saved-t2,answer,answer" {
		t.Fatal(events)
	}
	missing, err := p.Run(ctx, fixtureRequest("missing-final"), h)
	if err != nil || missing.Context != nil || missing.Usage == nil {
		t.Fatal("reused pre-tool gauge", missing.Context, err)
	}
	adaptertest.CheckContext(t, p, r.SessionID, missing)
	refused := errors.New("storage failed")
	h.OnEvent = func(_ context.Context, e provider.Event) error {
		if _, ok := e.Item.(provider.ToolFinished); ok {
			return refused
		}
		return nil
	}
	if got, err := p.Run(ctx, r, h); !errors.Is(err, refused) || !errors.Is(err, provider.ErrSessionLost) || got != (provider.Result{}) {
		t.Fatal(err)
	}
	p.Close()
	p = start()
	if _, err := p.Run(ctx, r, h); !errors.Is(err, ErrSessionLost) {
		t.Fatal(err)
	}
	if err := p.Rollback(ctx, "demo"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Run(ctx, fixtureRequest("resume"), h); err != nil {
		t.Fatal(err)
	}
}

func TestInterrupted(t *testing.T) {
	for _, test := range []struct {
		input string
		want  error
	}{{"unexpected", ErrIsolation}, {"crash", ErrWorkerLost}, {"cancel", context.DeadlineExceeded}} {
		t.Run(test.input, func(t *testing.T) {
			p := fixture(t)()
			ctx := t.Context()
			if test.input == "cancel" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 500*time.Millisecond)
				defer cancel()
			}
			req := fixtureRequest(test.input)
			req.Tools = nil
			_, err := p.Run(ctx, req, provider.Handlers{})
			if test.input == "crash" {
				adaptertest.CheckWorkerLoss(t, err, false)
			}
			if !errors.Is(err, test.want) {
				t.Fatal(err)
			}
			if _, err := p.Run(t.Context(), req, provider.Handlers{}); !errors.Is(err, ErrSessionLost) {
				t.Fatal(err)
			}
		})
	}
}

func TestBusyAndClose(t *testing.T) {
	p := fixture(t)()
	entered := make(chan struct{})
	done := make(chan error, 1)
	var count atomic.Int32
	h := provider.Handlers{OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
		if count.Add(1) == 1 {
			close(entered)
		}
		<-ctx.Done()
		return provider.ToolResult{}, ctx.Err()
	}}
	r := fixtureRequest("run")
	ctx := t.Context()
	go func() { _, err := p.Run(ctx, r, h); done <- err }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatal(err)
	}
	if _, err := p.Run(ctx, r, h); !errors.Is(err, provider.ErrSessionBusy) {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestBridgeValidation(t *testing.T) {
	list := fixtureRequest("run").Tools
	tbridge := &tools{list: list, seen: map[string]bool{}, changed: make(chan struct{})}
	if err := tbridge.announce("1", "mcp_app_lookup", nil); err != nil {
		t.Fatal(err)
	}
	if err := tbridge.announce("1", "mcp_app_lookup", nil); !errors.Is(err, ErrProtocol) {
		t.Fatal(err)
	}
	if err := tbridge.announce("2", "manage_task", nil); !errors.Is(err, ErrIsolation) {
		t.Fatal(err)
	}
	for _, data := range []string{
		`{"sessionId":"wrong","options":[{"kind":"allow_once","optionId":"yes"}],"toolCall":{"toolCallId":"1","name":"mcp_app_lookup"}}`,
		`{"sessionId":"a","options":[{"kind":"allow_always","optionId":"yes"}],"toolCall":{"toolCallId":"1","name":"mcp_app_lookup"}}`,
		`{"sessionId":"a","options":[{"kind":"allow_once","optionId":"yes"}],"toolCall":{"toolCallId":"1","name":"run_command"}}`,
	} {
		if err := tbridge.permission(json.RawMessage("3"), json.RawMessage(data), "a"); !errors.Is(err, ErrIsolation) {
			t.Fatal(err)
		}
	}
	args, err := canonical(json.RawMessage(`{"toolSummary":"summary","x":9007199254740993,"a":true}`), true)
	if err != nil || string(args) != `{"a":true,"x":9007199254740993}` {
		t.Fatal(string(args), err)
	}
}

func TestInvalidInput(t *testing.T) {
	p := fixture(t)()
	for _, input := range []string{"", "  "} {
		req := fixtureRequest(input)
		req.Tools = nil
		if _, err := p.Run(t.Context(), req, provider.Handlers{}); err == nil {
			t.Fatal("invalid prompt accepted")
		}
	}
	req := fixtureRequest("test")
	req.Tools[0].InputSchema = json.RawMessage(`{"type":"object","properties":{"toolSummary":{"type":"string"}}}`)
	if _, err := p.Run(t.Context(), req, provider.Handlers{OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
		return provider.ToolResult{}, nil
	}}); err == nil {
		t.Fatal("reserved parameter accepted")
	}
}

func TestUnverifiedForkAndUnexpectedTail(t *testing.T) {
	p := fixture(t)()
	req := fixtureRequest("resume")
	req.Tools = nil
	ctx := t.Context()
	if _, err := p.Run(ctx, req, provider.Handlers{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.work, "changed"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Run(ctx, req, provider.Handlers{}); !errors.Is(err, ErrSessionLost) {
		t.Fatal("unexpected replay tail", err)
	}
	if err := p.Rollback(ctx, "demo"); !errors.Is(err, ErrSessionLost) {
		t.Fatal("unverified fork", err)
	}
	if err := os.Remove(filepath.Join(p.work, "changed")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Run(ctx, req, provider.Handlers{}); !errors.Is(err, ErrSessionLost) {
		t.Fatal("lost marker", err)
	}
	if err := p.Rollback(ctx, "demo"); err != nil {
		t.Fatal(err)
	}
}

func TestAmbiguousMCP(t *testing.T) {
	b := &tools{queue: []*pending{{id: "1", name: "lookup"}, {id: "2", name: "lookup"}}}
	if _, err := b.match(t.Context(), "lookup", json.RawMessage("{}")); !errors.Is(err, ErrIsolation) {
		t.Fatal(err)
	}
	b.queue[0].preview = json.RawMessage(`{"key":1}`)
	b.queue[0].result = &provider.ToolResult{Text: "one"}
	if _, err := b.match(t.Context(), "lookup", json.RawMessage(`{"key":2}`)); !errors.Is(err, ErrIsolation) {
		t.Fatal(err)
	}
	if item, err := b.match(t.Context(), "lookup", json.RawMessage(`{"key":1}`)); err != nil || item.id != "1" {
		t.Fatal(item, err)
	}
}

func TestLifecycle(t *testing.T) {
	opts := provider.RuntimeOptions{MaxConcurrentRuns: 1}
	start := fixtureWithRuntime(t, opts)
	adaptertest.Lifecycle(t, func() adaptertest.Provider { return start() }, fixtureRequest("run"))
}

func TestInspectRecovery(t *testing.T) {
	p := fixture(t)()
	ctx := t.Context()
	req := fixtureRequest("resume")
	h := provider.Handlers{OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
		return provider.ToolResult{}, errors.New("unexpected execution")
	}}
	if _, err := p.Run(ctx, req, h); err != nil {
		t.Fatal(err)
	}
	req.Input = "crash"
	req.RunID = "interrupted"
	if _, err := p.Run(ctx, req, h); !errors.Is(err, ErrSessionLost) {
		t.Fatal(err)
	}
	for _, mode := range []string{"visible", "failed", "ambiguous", "unanchored", "missing", "foreign"} {
		t.Run(mode, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(p.work, "inspection"), []byte(mode), 0600); err != nil {
				t.Fatal(err)
			}
			report, err := p.InspectRecovery(ctx, req.SessionID)
			if mode == "foreign" {
				if !errors.Is(err, ErrIsolation) {
					t.Fatal("foreign session", err)
				}
				return
			}
			if err != nil || report.RunID != req.RunID || report.NativeState != provider.NativeRunUnknown || report.CanAdopt || !report.ItemsPartial || report.CanRollback != (mode == "visible" || mode == "failed" || mode == "ambiguous") {
				t.Fatal(report, err)
			}
			if mode != "visible" && mode != "failed" {
				if len(report.Items) != 0 {
					t.Fatal("unrelated history", report)
				}
				return
			}
			if mode == "failed" {
				if len(report.Items) != 2 {
					t.Fatal("invented an answer", report)
				}
			} else if len(report.Items) != 3 || report.Items[2] != (provider.AssistantMessage{Text: "onetwo"}) {
				t.Fatal(report)
			}
			if report.Items[0] != (provider.UserMessage{Text: req.Input}) {
				t.Fatal(report)
			}
			call, ok := report.Items[1].(provider.ToolCall)
			if !ok || call.ID != "t" || call.Name != "lookup" || string(call.Arguments) != `{"key":1}` {
				t.Fatal(call)
			}
		})
	}
}

func TestCacheWriteUsage(t *testing.T) {
	first := (&counts{InputTokens: new(int64(8)), CachedWriteTokens: new(int64(3))}).usage()
	next := (&counts{InputTokens: new(int64(2)), CachedWriteTokens: new(int64(0))}).usage()
	if got := sumUsage(first, next); *got.InputTokens != 13 || got.CacheWriteTokens == nil || *got.CacheWriteTokens != 3 || got.CachedInputTokens != nil {
		t.Fatal("incorrect cache write aggregation")
	}
	if got := sumUsage(first, (&counts{InputTokens: new(int64(2))}).usage()); got.CacheWriteTokens != nil {
		t.Fatal("missing counter inferred from another turn")
	}
}

// The login is refused after the prompt was sent. The turn is over then, and can be
// rolled back.
func TestRefusedLogin(t *testing.T) {
	start := fixture(t)
	p, ctx := start(), t.Context()
	h := provider.Handlers{OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
		return provider.ToolResult{Text: "found"}, nil
	}}
	first := fixtureRequest("resume")
	if _, err := p.Run(ctx, first, h); err != nil {
		t.Fatal(err)
	}
	r := fixtureRequest("refused")
	if _, err := p.Run(ctx, r, h); !errors.Is(err, provider.ErrLoginRefused) || !errors.Is(err, ErrSessionLost) {
		t.Fatal(err)
	}
	p.Close()
	p = start()
	defer p.Close()
	report, err := p.InspectRecovery(ctx, r.SessionID)
	if err != nil || report.CanAdopt || !report.CanRollback || !report.Ended {
		t.Fatal(report, err)
	}
	if err := p.Rollback(ctx, r.SessionID); err != nil {
		t.Fatal(err)
	}
}
