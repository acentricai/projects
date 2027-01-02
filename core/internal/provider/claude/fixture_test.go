package claude

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
	"github.com/acentricai/projects/core/internal/provider/internal/session"
)

const model = "claude-sonnet-5-6"

func example(session, input string) adapter.Request {
	return adapter.Request{
		AccountID: "demo", SessionID: session, Input: input, Model: model,
		Instructions: "Follow the application instructions.",
		Tools: []provider.Tool{{
			Name: "lookup", Description: "Find a label by number.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"key":{"type":"number"}},"required":["key"]}`),
		}},
	}
}

type wire struct {
	OutputConfig     struct{ Effort string } `json:"output_config"`
	Messages, System json.RawMessage
	Tools            []struct{ Name string }
	Speed, Model     string
}

func fixture(t *testing.T, answer func(int, wire) string) (func() *testProvider, *atomic.Int32) {
	t.Helper()
	return fixtureWithRuntime(t, provider.RuntimeOptions{}, answer)
}

func fixtureWithRuntime(t *testing.T, opts provider.RuntimeOptions, answer func(int, wire) string) (func() *testProvider, *atomic.Int32) {
	home := t.TempDir()
	url, n := fixtureEndpoint(t, answer)
	return func() *testProvider {
		return openFixture(t, Options{Profile: provider.Profile{Home: home, AccountID: "demo"}, Runtime: opts}, url)
	}, n
}

func fixtureEndpoint(t *testing.T, answer func(int, wire) string) (string, *atomic.Int32) {
	return endpointWithUsage(t, answer, 0, 34)
}
func endpointWithUsage(t *testing.T, answer func(int, wire) string, largeAt, largeInput int) (string, *atomic.Int32) {
	return modelEndpoint(t, answer, largeAt, largeInput, model, nil)
}
func modelEndpoint(t *testing.T, answer func(int, wire) string, largeAt, largeInput int, model string, responseSpeed func(int) string) (string, *atomic.Int32) {
	return streamEndpoint(t, func(i int, req wire, _ http.ResponseWriter, _ *http.Request) string {
		return answer(i, req)
	}, largeAt, largeInput, model, responseSpeed)
}

// needSDK skips a test in make check, where only Go is installed.
func needSDK(t *testing.T) {
	t.Helper()
	if os.Getenv("SYSTEM_TESTS") == "" {
		t.Skip("needs the installed Agent SDK, run make contract")
	}
}

func streamEndpoint(t *testing.T, answer func(int, wire, http.ResponseWriter, *http.Request) string, largeAt, largeInput int, model string, responseSpeed func(int) string) (string, *atomic.Int32) {
	t.Helper()
	needSDK(t)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
		}
		var req wire
		if r.Header.Get("X-Api-Key") != "fixture" || r.Header.Get("Authorization") != "" || json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Error("invalid fixture request")
			w.WriteHeader(400)
			return
		}
		if req.Speed == "fast" && responseSpeed == nil || req.Model != model || !strings.Contains(string(req.System), "Follow the application instructions.") {
			t.Errorf("unexpected settings: %s %s %s", req.Speed, req.Model, req.System)
		}
		i := int(n.Add(1))
		text := answer(i, req, w, r)
		if r.Context().Err() != nil {
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		emit := func(kind, fields string) { fmt.Fprintf(w, "event: %s\ndata: {\"type\":%q%s}\n\n", kind, kind, fields) }
		tokens := 34
		if i == largeAt {
			tokens = largeInput
		}
		speed := ""
		if responseSpeed != nil {
			if v := responseSpeed(i); v != "" {
				speed = fmt.Sprintf(`,"speed":%q`, v)
			}
		}
		emit("message_start", fmt.Sprintf(`,"message":{"id":"msg_%d","type":"message","role":"assistant","model":%q,"content":[],"stop_reason":null,"usage":{"input_tokens":%d,"cache_creation_input_tokens":5,"cache_read_input_tokens":6,"output_tokens":1%s}}`, i, model, tokens, speed))
		stop := "end_turn"
		for j, part := range strings.Split(text, "|") {
			index := fmt.Sprintf(`,"index":%d`, j)
			if strings.HasPrefix(part, "tool:") {
				stop = "tool_use"
				id := i + j*100
				emit("content_block_start", index+fmt.Sprintf(`,"content_block":{"type":"tool_use","id":"toolu_%d","name":%q,"input":{}}`, id, strings.TrimPrefix(part, "tool:")))
				emit("content_block_delta", index+fmt.Sprintf(`,"delta":{"type":"input_json_delta","partial_json":"{\"key\":%d}"}`, id))
			} else {
				emit("content_block_start", index+`,"content_block":{"type":"text","text":""}`)
				emit("content_block_delta", index+fmt.Sprintf(`,"delta":{"type":"text_delta","text":%q}`, part))
			}
			emit("content_block_stop", index)
		}
		emit("message_delta", fmt.Sprintf(`,"delta":{"stop_reason":%q,"stop_sequence":null},"usage":{"output_tokens":15}`, stop))
		emit("message_stop", "")
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &n
}

func openFixture(t *testing.T, opts Options, url string) *testProvider {
	t.Helper()
	if opts.SDKDir == "" {
		opts.SDKDir = os.Getenv("TEST_CLAUDE_SDK")
	}
	p, err := open(t.Context(), opts, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return managed(p)
}

// testProvider creates the session of a request when it first runs.
type testProvider struct {
	*Provider
	managed adaptertest.Managed
}

func managed(p *Provider) *testProvider {
	return &testProvider{p, adaptertest.Managed{Provider: p}}
}

func (p *testProvider) Run(ctx context.Context, r adapter.Request, h provider.Handlers) (provider.Result, error) {
	return p.managed.Run(ctx, r, h)
}

func (p *testProvider) PrepareHandoff(r adapter.Request, h provider.History, o provider.HandoffOptions) (*provider.Handoff, error) {
	return p.managed.PrepareHandoff(r, h, o)
}

func (p *testProvider) PrepareReturn(ctx context.Context, r adapter.Request, h provider.History, o provider.HandoffOptions) (*provider.Handoff, error) {
	return p.managed.PrepareReturn(ctx, r, h, o)
}

const lookup = "tool:mcp__app__lookup"

func TestLoop(t *testing.T) {
	start, n := fixture(t, func(i int, r wire) string {
		if len(r.Tools) != 1 || r.Tools[0].Name != "mcp__app__lookup" {
			t.Errorf("tools: %v", r.Tools)
		}
		if i >= 2 && !strings.Contains(string(r.Messages), "label-one") {
			t.Errorf("lost result: %s", r.Messages)
		}
		if i >= 3 && (!strings.Contains(string(r.Messages), "denied") || !strings.Contains(string(r.Messages), `"is_error":true`)) {
			t.Errorf("lost denial: %s", r.Messages)
		}
		if i <= 2 {
			return lookup
		}
		if i == 4 && (!strings.Contains(string(r.Messages), "turn-one") || !strings.Contains(string(r.Messages), "answer-3")) {
			t.Errorf("lost history: %s", r.Messages)
		}
		return fmt.Sprintf("answer-%d", i)
	})
	p := start()
	req := example("a", "turn-one")
	req.RunID = "first"
	var events []provider.Event
	h := provider.Handlers{
		OnEvent: func(ctx context.Context, e provider.Event) error {
			events = append(events, e)
			return nil
		},
		OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
			if c.Name != "lookup" || c.ID != fmt.Sprintf("toolu_%d", n.Load()) || string(c.Arguments) != fmt.Sprintf(`{"key":%d}`, n.Load()) {
				return provider.ToolResult{}, errors.New("bad tool call")
			}
			if n.Load() == 2 {
				return provider.ToolResult{Text: "denied", IsError: true}, nil
			}
			return provider.ToolResult{Text: "label-one"}, nil
		},
	}
	var first provider.Result
	check := func(calls int32) {
		t.Helper()
		res, err := p.Run(t.Context(), req, h)
		if err != nil {
			t.Fatalf("after %d requests, %v: %v", n.Load(), events, err)
		}
		if n.Load() != calls || res.Text != fmt.Sprintf("answer-%d", calls) || len(events) != int(calls+2) {
			t.Fatal(n.Load(), res.Text, events)
		}
		last := events[len(events)-1]
		if res.RunID != req.RunID || last.RunID != res.RunID || last.Sequence != res.FinalSequence || last.Item.(provider.AssistantMessage).Text != res.Text {
			t.Fatal(last, res)
		}
		c := res.Context
		if c == nil || c.Basis != provider.ContextSessionEstimate || c.UsedTokens <= 0 || c.WindowTokens <= 0 || c.AutoCompactAt == nil || *c.AutoCompactAt >= c.WindowTokens {
			t.Fatalf("missing context: %+v", c)
		}
		t.Logf("context %d/%d, threshold %d", c.UsedTokens, c.WindowTokens, *c.AutoCompactAt)
		adaptertest.CheckContext(t, p, req.SessionID, res)
		k := int64(1)
		if calls == 3 {
			first = res
			k = 3
		}
		if res.FinalSequence != uint64(2*k-1) {
			t.Fatal(res)
		}
		u := res.Usage
		if u == nil || u.InputTokens == nil || u.OutputTokens == nil || u.CachedInputTokens == nil || u.CacheWriteTokens == nil {
			t.Fatal("missing usage")
		}
		if *u.InputTokens != 45*k || *u.CachedInputTokens != 6*k || *u.CacheWriteTokens != 5*k || *u.OutputTokens != 15*k {
			t.Errorf("usage: %d/%d/%d/%d", *u.InputTokens, *u.CachedInputTokens, *u.CacheWriteTokens, *u.OutputTokens)
		}
	}
	check(3)
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p = start()
	adaptertest.CheckContext(t, p, req.SessionID, first)
	req.Input = "turn-two"
	req.RunID = "second"
	check(4)
}

func TestOptionalContext(t *testing.T) {
	// Replace only the summary control request in a disposable host. The native
	// query, transcript, usage and final checkpoint still run end to end.
	for name, replacement := range map[string]string{
		"unavailable": `Promise.reject(new Error("unsupported"))`,
		"timeout":     `new Promise(() => {})`,
		"disabled":    `Promise.resolve({totalTokens:0,rawMaxTokens:100,isAutoCompactEnabled:false,autoCompactThreshold:80})`,
	} {
		t.Run(name, func(t *testing.T) {
			start, count := fixture(t, func(int, wire) string { return "done" })
			p := start()
			source, err := os.ReadFile(p.host)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if err := os.Symlink(filepath.Join(filepath.Dir(p.host), "node_modules"), filepath.Join(dir, "node_modules")); err != nil {
				t.Fatal(err)
			}
			p.host = filepath.Join(dir, "host.mjs")
			modified := strings.Replace(string(source), `q.getContextUsage({ detail: "summary" })`, replacement, 1)
			if err := os.WriteFile(p.host, []byte(modified), 0600); err != nil {
				t.Fatal(err)
			}
			r := example("optional", "test")
			r.Tools = nil
			res, err := p.Run(t.Context(), r, provider.Handlers{})
			if err != nil || res.Text != "done" || res.Usage == nil || count.Load() != 1 {
				t.Fatalf("result %+v %v", res, err)
			}
			if name == "disabled" {
				want := provider.ContextUsage{WindowTokens: 100, Basis: provider.ContextSessionEstimate}
				if res.Context == nil || *res.Context != want {
					t.Fatalf("context %+v", res.Context)
				}
			} else if res.Context != nil {
				t.Fatalf("unexpected context %+v", res.Context)
			}
			adaptertest.CheckContext(t, p, r.SessionID, res)
		})
	}
}

func TestInterruptedRollback(t *testing.T) {
	start, n := fixture(t, func(i int, r wire) string {
		switch i {
		case 1:
			return "committed-answer"
		case 2:
			return lookup
		case 3:
			messages := string(r.Messages)
			if !strings.Contains(messages, "committed-answer") || strings.Contains(messages, "interrupted-prompt") || strings.Contains(messages, "toolu_2") {
				t.Errorf("wrong fork: %s", messages)
			}
			return "recovered"
		default:
			t.Errorf("unexpected request %d", i)
			return "stop"
		}
	})
	ctx := t.Context()
	p := start()
	req := example("a", "initial")
	refused := errors.New("failed to store tool result")
	h := provider.Handlers{
		OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
			return provider.ToolResult{Text: "effect"}, nil
		},
		OnEvent: func(_ context.Context, e provider.Event) error {
			if _, ok := e.Item.(provider.ToolFinished); ok {
				return refused
			}
			return nil
		},
	}
	if _, err := p.Run(ctx, req, h); err != nil {
		t.Fatal(err)
	}
	req.Input = "interrupted-prompt"
	if got, err := p.Run(ctx, req, h); !errors.Is(err, refused) || !errors.Is(err, provider.ErrSessionLost) || got != (provider.Result{}) {
		t.Fatal(err)
	}
	p.Close()
	p = start()
	req.Input = "continue"
	if _, err := p.Run(ctx, req, h); !errors.Is(err, ErrSessionLost) {
		t.Fatal(err)
	}
	if err := p.Rollback(ctx, req.SessionID); err != nil {
		t.Fatal(err)
	}
	if n.Load() != 2 {
		t.Fatal("rollback triggered inference")
	}
	if res, err := p.Run(ctx, req, h); err != nil || res.Text != "recovered" {
		t.Fatal(err, res.Text)
	}
}

func TestCancelAndConcurrency(t *testing.T) {
	start, n := fixture(t, func(i int, r wire) string {
		if i == 1 {
			return lookup
		}
		if i != 2 || len(r.Tools) != 0 || strings.Contains(string(r.Messages), "held") {
			t.Errorf("unexpected sibling request %d: %+v", i, r.Tools)
		}
		return "other"
	})
	p := start()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := example("a", "held")
	entered := make(chan struct{})
	h := provider.Handlers{OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
		close(entered)
		<-ctx.Done()
		return provider.ToolResult{}, ctx.Err()
	}}
	done := make(chan error, 1)
	go func() { _, err := p.Run(ctx, req, h); done <- err }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatal(err)
	}
	if _, err := p.Run(ctx, req, h); !errors.Is(err, provider.ErrSessionBusy) {
		t.Fatal(err)
	}
	sibling := example("b", "other")
	sibling.Tools = nil
	if result, err := p.Run(ctx, sibling, provider.Handlers{}); err != nil || result.Text != "other" {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := p.Run(t.Context(), req, h); !errors.Is(err, ErrSessionLost) {
		t.Fatal(err)
	}
	if err := p.Rollback(t.Context(), "a"); err != nil {
		t.Fatal(err)
	}
	if n.Load() != 2 {
		t.Fatal("unexpected continuation")
	}
}

func TestRejectBuiltin(t *testing.T) {
	start, _ := fixture(t, func(i int, r wire) string {
		if i != 1 {
			// A native rejection can reach the model before the SDK observes
			// a hallucinated tool. It must never be reported as executed.
			if i > 2 || !strings.Contains(string(r.Messages), `"is_error":true`) {
				t.Errorf("unexpected continuation: %s", r.Messages)
			}
			return "done"
		}
		return "tool:Bash"
	})
	p := start()
	_, err := p.Run(t.Context(), example("a", "bad"), provider.Handlers{OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
		t.Error("called undeclared tool")
		return provider.ToolResult{}, nil
	}})
	if !errors.Is(err, ErrIsolation) {
		t.Fatal(err)
	}
}

func TestWorkerCrash(t *testing.T) {
	start, n := fixture(t, func(i int, r wire) string {
		if i != 1 {
			t.Errorf("worker crash continued inference")
			return "stop"
		}
		return lookup
	})
	p := start()
	// Use the actual Node process and CLI. Record only the process ID.
	wrapper := filepath.Join(p.home, "crash.mjs")
	js := fmt.Sprintf("import {writeFileSync} from 'node:fs'; writeFileSync('pid',String(process.pid)); await import(%q);", p.host)
	if err := os.WriteFile(wrapper, []byte(js), 0600); err != nil {
		t.Fatal(err)
	}
	p.host = wrapper
	req := example("a", "crash")
	h := provider.Handlers{OnToolCall: func(ctx context.Context, _ provider.ToolCall) (provider.ToolResult, error) {
		data, err := os.ReadFile(filepath.Join(p.work(), "pid"))
		if err != nil {
			return provider.ToolResult{}, err
		}
		pid, err := strconv.Atoi(string(data))
		if err != nil || pid <= 1 {
			return provider.ToolResult{}, errors.New("missing pid")
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			return provider.ToolResult{}, err
		}
		<-ctx.Done()
		return provider.ToolResult{}, ctx.Err()
	}}
	_, err := p.Run(t.Context(), req, h)
	adaptertest.CheckWorkerLoss(t, err, false)
	if !errors.Is(err, ErrWorkerLost) {
		t.Fatal(err)
	}
	p.Close()
	p = start()
	if _, err := p.Run(t.Context(), req, h); !errors.Is(err, ErrSessionLost) || n.Load() != 1 {
		t.Fatal(err)
	}
}

func TestMissingTranscript(t *testing.T) {
	start, n := fixture(t, func(i int, r wire) string { return "answer" })
	p := start()
	req := example("a", "one")
	req.Tools = nil
	if _, err := p.Run(t.Context(), req, provider.Handlers{}); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(p.home, "projects"), filepath.Join(p.home, "missing")); err != nil {
		t.Fatal(err)
	}
	req.RunID = "resume-failed"
	if _, err := p.Run(t.Context(), req, provider.Handlers{}); !errors.Is(err, ErrSessionLost) || n.Load() != 1 {
		t.Fatal(err)
	}
	// The session is lost, but the new run never reached the model.
	report, err := p.InspectRecovery(t.Context(), req.SessionID)
	if err != nil || report.NativeState != provider.NativeRunUnknown || report.CanRollback || report.CanAdopt || report.RunID != "" || len(report.Items) != 0 {
		t.Fatal("missing native transcript", report, err)
	}
}

func TestMultipleCallsAndInterimText(t *testing.T) {
	start, n := fixture(t, func(i int, r wire) string {
		if i == 1 {
			return "checking|" + lookup + "|" + lookup
		}
		for _, label := range []string{"label-toolu_101", "label-toolu_201"} {
			if !strings.Contains(string(r.Messages), label) {
				t.Errorf("missing %s", label)
			}
		}
		return "finished"
	})
	var events []string
	p := start()
	result, err := p.Run(t.Context(), example("many", "two calls"), provider.Handlers{
		OnEvent: func(_ context.Context, e provider.Event) error {
			switch v := e.Item.(type) {
			case provider.AssistantMessage:
				events = append(events, v.Text)
			case provider.ToolCall:
				events = append(events, v.ID)
			case provider.ToolFinished:
				events = append(events, v.Result.Text)
			}
			return nil
		},
		OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
			return provider.ToolResult{Text: "label-" + c.ID}, nil
		},
	})
	if err != nil || result.Text != "finished" || n.Load() != 2 || len(events) != 6 || events[0] != "checking" || events[5] != "finished" {
		t.Fatal(err, events)
	}
}

func TestShutdownWhileToolPending(t *testing.T) {
	start, n := fixture(t, func(i int, r wire) string {
		if i > 1 {
			t.Error("unexpected continuation")
			return "stop"
		}
		return lookup
	})
	p := start()
	ctx := t.Context()
	entered := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := p.Run(ctx, example("a", "wait"), provider.Handlers{OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
			close(entered)
			<-ctx.Done()
			return provider.ToolResult{}, ctx.Err()
		}})
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, context.Canceled) || n.Load() != 1 {
		t.Fatal(err)
	}
}

func TestPrivateHomeDoesNotInheritLogin(t *testing.T) {
	needSDK(t)
	t.Setenv("ANTHROPIC_API_KEY", "fixture")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "fixture")
	p, err := New(t.Context(), Options{SDKDir: os.Getenv("TEST_CLAUDE_SDK"), Profile: provider.Profile{Home: t.TempDir(), AccountID: "test"}})
	if p != nil {
		p.Close()
	}
	if !errors.Is(err, ErrLogin) {
		t.Fatalf("expected a signed-out profile, got %v", err)
	}
}

func TestLiteralInputAndFailedAcknowledgment(t *testing.T) {
	const prompt = "/clear @sample.txt"
	start, n := fixture(t, func(i int, r wire) string {
		if !strings.Contains(string(r.Messages), prompt) || strings.Contains(string(r.Messages), "private contents") {
			t.Error("expected literal user prompt")
		}
		if i != 1 {
			t.Error("unexpected continuation")
			return "done"
		}
		return lookup
	})
	p := start()
	if err := os.WriteFile(filepath.Join(p.work(), "sample.txt"), []byte("private contents"), 0600); err != nil {
		t.Fatal(err)
	}
	refused := errors.New("application database unavailable")
	_, err := p.Run(t.Context(), example("s", prompt), provider.Handlers{
		OnEvent: func(_ context.Context, e provider.Event) error {
			if _, ok := e.Item.(provider.ToolCall); ok {
				return refused
			}
			return nil
		},
		OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
			t.Error("application action dispatched without acknowledgment")
			return provider.ToolResult{}, nil
		},
	})
	if !errors.Is(err, refused) || n.Load() != 1 {
		t.Fatal(err, n.Load())
	}
}

func TestLifecycle(t *testing.T) {
	opts := provider.RuntimeOptions{MaxConcurrentRuns: 1}
	start, _ := fixtureWithRuntime(t, opts, func(_ int, r wire) string {
		if strings.Contains(string(r.Messages), "tool_result") {
			return "done"
		}
		return lookup
	})
	adaptertest.Lifecycle(t, func() adaptertest.Provider { return start() }, example("session", "wait"))
}

func TestCrashRecovery(t *testing.T) {
	adaptertest.Crash(t, example("crash", "run"), func(t *testing.T, first bool) (string, func() int32) {
		toolRequest := 2
		if first {
			toolRequest = 1
		}
		url, n := fixtureEndpoint(t, func(i int, _ wire) string {
			if i == toolRequest {
				return lookup
			}
			return "answer"
		})
		return url, n.Load
	}, func(t *testing.T, home, url string) adaptertest.Provider {
		return openFixture(t, Options{Profile: provider.Profile{Home: home, AccountID: "demo"}}, url)
	}, "adopt")
}

func TestInspectCompleted(t *testing.T) {
	for _, label := range []string{"saved", ""} {
		t.Run("label="+label, func(t *testing.T) {
			images := []provider.Image{adaptertest.Swatches(false), adaptertest.Swatches(true)}
			home := t.TempDir()
			url, n := fixtureEndpoint(t, func(i int, r wire) string {
				if i == 1 {
					return lookup
				}
				if i == 2 {
					text := string(r.Messages)
					for _, im := range images {
						_, tail, ok := strings.Cut(text, base64.StdEncoding.EncodeToString(im.Data))
						if !ok {
							t.Error("missing tool image in native inference")
							break
						}
						text = tail
					}
				}
				return "answer"
			})
			open := func() adaptertest.Provider {
				return openFixture(t, Options{Profile: provider.Profile{Home: home, AccountID: "demo"}}, url)
			}
			adaptertest.InspectToolResult(t, open, example("inspect", "lookup"), filepath.Join(session.Dir(home), session.Digest("inspect")+".json"), n.Load, provider.ToolResult{Text: label, Images: images})
		})
	}
}

func TestCheckpointCorruption(t *testing.T) {
	home := t.TempDir()
	url, n := fixtureEndpoint(t, func(int, wire) string { return "answer" })
	r := example("corrupt", "hello")
	adaptertest.Corruption(t, r, filepath.Join(session.Dir(home), session.Digest(r.SessionID)+".json"), false, func() (adaptertest.Provider, error) {
		return openFixture(t, Options{Profile: provider.Profile{Home: home, AccountID: "demo"}}, url), nil
	})
	if n.Load() != 1 {
		t.Fatal("unexpected model call")
	}
}

// The native program must not give up on a tool that takes long, such as a command.
func TestDelayedTool(t *testing.T) {
	start, n := fixture(t, func(i int, r wire) string {
		if i == 1 {
			return lookup
		}
		if i != 2 || !strings.Contains(string(r.Messages), "late-label") {
			t.Errorf("continued without application result %s", r.Messages)
		}
		return "done"
	})
	p := start()
	res, err := p.Run(t.Context(), example("slow", "lookup"), provider.Handlers{
		OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
			select {
			case <-time.After(95 * time.Second):
				return provider.ToolResult{Text: "late-label"}, nil
			case <-ctx.Done():
				return provider.ToolResult{}, ctx.Err()
			}
		},
	})
	if err != nil || n.Load() != 2 || res.Text != "done" {
		t.Fatal(err, n.Load())
	}
}

// Verbatim prompts disable both slash commands and @file expansion in the
// real SDK. Check the inference wire, not just our SDK configuration.
func TestLiteralPrompt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(path, []byte("not-for-inference"), 0600); err != nil {
		t.Fatal(err)
	}
	text := "/compact @" + path
	start, n := fixture(t, func(_ int, r wire) string {
		if !strings.Contains(string(r.Messages), text) || strings.Contains(string(r.Messages), "not-for-inference") {
			t.Error("prompt was expanded")
		}
		return "literal"
	})
	req := example("literal", text)
	req.Tools = nil
	res, err := start().Run(t.Context(), req, provider.Handlers{})
	if err != nil || res.Text != "literal" || n.Load() != 1 {
		t.Fatal("prompt was not delivered exactly once", err)
	}
}

// LoopFixture is the model endpoint for the cross-package adoption test.
func LoopFixture(t *testing.T, two, steer bool) func(context.Context, provider.Profile) (provider.Provider, error) {
	url, _ := fixtureEndpoint(t, func(i int, req wire) string {
		if i == 1 {
			if two {
				return lookup + "|" + lookup
			}
			return lookup
		}
		if steer && i == 2 && !strings.Contains(string(req.Messages), "revise the answer") {
			return "early"
		}
		return "answer"
	})
	return func(ctx context.Context, p provider.Profile) (provider.Provider, error) {
		return open(ctx, Options{SDKDir: os.Getenv("TEST_CLAUDE_SDK"), Profile: p}, url)
	}
}
