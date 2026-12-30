package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
)

type wireTool struct {
	Type, Name string
	Tools      []wireTool
}
type inference struct {
	ServiceTier string `json:"service_tier"`
	Reasoning   struct{ Effort string }

	Key          string `json:"prompt_cache_key"`
	Instructions string
	Input        []struct {
		Tools                    []wireTool
		Type, Role, Name, Output string
		CallID                   string `json:"call_id"`
		Content                  []struct {
			Text     string
			Type     string
			ImageURL string `json:"image_url"`
		}
	}
	Tools []wireTool
}

func fixture(t *testing.T, answer func(http.ResponseWriter, *http.Request, inference)) *testProvider {
	t.Helper()
	return fixtureAt(t, t.TempDir(), answer)
}

func fixtureAt(t *testing.T, home string, answer func(http.ResponseWriter, *http.Request, inference)) *testProvider {
	t.Helper()
	return fixtureWithOptions(t, Options{Profile: provider.Profile{Home: home}}, answer)
}

func fixtureWithOptions(t *testing.T, opts Options, answer func(http.ResponseWriter, *http.Request, inference)) *testProvider {
	t.Helper()
	return openFixture(t, opts, fixtureEndpoint(t, answer))
}

func fixtureEndpoint(t *testing.T, answer func(http.ResponseWriter, *http.Request, inference)) string {
	t.Helper()
	needCLI(t)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" || r.Method != "POST" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "" {
			t.Error("unexpected authorization")
			w.WriteHeader(403)
			return
		}
		var in inference
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		answer(w, r, in)
	}))
	t.Cleanup(api.Close)
	return api.URL
}

func openFixture(t *testing.T, opts Options, url string) *testProvider {
	t.Helper()
	p, err := tryFixture(t, opts, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

func tryFixture(t *testing.T, opts Options, url string, extra ...string) (*testProvider, error) {
	t.Helper()
	needCLI(t)
	args := []string{"-c", `model_provider="fixture"`, "-c", fmt.Sprintf(`model_providers.fixture={name="fixture",base_url="%s/v1",wire_api="responses",requires_openai_auth=false,supports_websockets=false,request_max_retries=0,stream_max_retries=0}`, url)}
	opts.AccountID = "test"
	p, err := open(t.Context(), opts, "fixture", append(args, extra...)...)
	if err != nil {
		return nil, err
	}
	return managed(p), nil
}

// needCLI skips a test in make check, where only Go is installed.
func needCLI(t *testing.T) {
	t.Helper()
	if os.Getenv("SYSTEM_TESTS") == "" {
		t.Skip("needs the installed Codex CLI, run make contract")
	}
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

func emit(w http.ResponseWriter, input int, items ...obj) {
	send := func(e obj) { data, _ := json.Marshal(e); fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e["type"], data) }
	response := obj{"id": fmt.Sprintf("resp_%d", input)}
	send(obj{"type": "response.created", "response": response})
	for i, item := range items {
		send(obj{"type": "response.output_item.done", "item": item, "output_index": i})
	}
	response["usage"] = obj{"input_tokens": input, "input_tokens_details": obj{"cached_tokens": input / 2}, "output_tokens": 5, "total_tokens": input + 5}
	response["status"] = "completed"
	send(obj{"type": "response.completed", "response": response})
}

func call(n string) obj {
	return obj{"type": "function_call", "name": "lookup", "call_id": n, "arguments": `{"key":"` + n + `"}`}
}
func message(text string) obj {
	return obj{"type": "message", "id": "msg", "phase": "final_answer", "role": "assistant", "content": []obj{{"type": "output_text", "text": text}}}
}
func request(session string) adapter.Request {
	return adapter.Request{AccountID: "test", SessionID: session, Model: "gpt-6.3-astra", Instructions: "Use the lookup tool.", Input: "Look up the label.", Tools: []provider.Tool{{
		Name: "lookup", Description: "Get a test label", InputSchema: json.RawMessage(`{"type":"object","properties":{"key":{"type":"string"}},"required":["key"],"additionalProperties":false}`)}}}
}
func TestNativeTurn(t *testing.T) {
	var firstKey string
	var mu sync.Mutex
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	respond := func(w http.ResponseWriter, r *http.Request, in inference) {
		checkLookupOnly(t, in)
		mu.Lock()
		if firstKey == "" {
			firstKey = in.Key
		}
		if firstKey == "" || in.Key != firstKey || r.Header.Get("Session-Id") != firstKey {
			t.Error("cache or session identity changed")
		}
		mu.Unlock()
		results := 0
		for _, it := range in.Input {
			if it.Type == "function_call_output" {
				if it.Output != "label-"+it.CallID {
					t.Errorf("wrong tool response %q", it.Output)
				}
				results++
			}
		}
		switch results {
		case 0:
			emit(w, 100, call("one"), call("two"))
		case 2:
			if in.Input[len(in.Input)-1].Role == "user" {
				emit(w, 130, message("again"))
			} else {
				emit(w, 120, message("done"))
			}
		default:
			t.Errorf("received %d results", results)
			w.WriteHeader(400)
		}
	}
	p := fixture(t, respond)
	var events []provider.Event
	h := provider.Handlers{OnEvent: func(ctx context.Context, e provider.Event) error { events = append(events, e); return nil }, OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
		return provider.ToolResult{Text: "label-" + c.ID}, nil
	}}
	req := request("A")
	res, err := p.Run(ctx, req, h)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "done" || len(events) != 5 {
		t.Fatalf("%+v events: %v", res, events)
	}
	checkUsage(t, res.Usage, 220, 110, 10)
	checkResponseContext(t, res, 125)
	id := p.profile.lookup(digest([]byte(req.SessionID))).Thread
	home := p.profile.home
	p.Close()
	p = fixtureAt(t, home, respond)
	adaptertest.CheckContext(t, p, req.SessionID, res)
	req.Input = "Again"
	res, err = p.Run(ctx, req, h)
	if err != nil || res.Text != "again" || len(events) != 6 {
		t.Fatalf("second turn: %+v %v, events=%v", res, err, events)
	}
	checkUsage(t, res.Usage, 130, 65, 5)
	checkResponseContext(t, res, 135)
	if p.profile.lookup(digest([]byte(req.SessionID))).Thread != id {
		t.Fatal("thread replaced")
	}
}
func checkResponseContext(t *testing.T, result provider.Result, used int64) {
	t.Helper()
	want := provider.ContextUsage{Basis: provider.ContextLastResponse, UsedTokens: used, WindowTokens: 258400}
	if result.Context == nil || *result.Context != want {
		t.Fatalf("context: %+v, want %+v", result.Context, want)
	}
}

func TestContextAfterAutoCompact(t *testing.T) {
	var n atomic.Int32
	url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
		switch n.Add(1) {
		case 1:
			emit(w, 16000, call("read"))
		case 2:
			if !strings.Contains(fmt.Sprint(in.Input), "SUMMARIZE_TAG") {
				t.Error("expected native compaction prompt")
			}
			emit(w, 240, message("compact summary"))
		case 3:
			if !strings.Contains(fmt.Sprint(in.Input), "compact summary") {
				t.Error("missing summary")
			}
			emit(w, 260, message("answer"))
		default:
			t.Error("unexpected inference")
			w.WriteHeader(400)
		}
	})
	p, err := tryFixture(t, Options{Profile: provider.Profile{Home: t.TempDir()}}, url, "-c", `compact_prompt="SUMMARIZE_TAG"`)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	r := request("compact")
	r.Compaction.CodexAutoCompactAt = 12000
	var updates []provider.CompactionUpdate
	res, err := p.Run(t.Context(), r, provider.Handlers{OnCompaction: func(_ context.Context, u provider.CompactionUpdate) error { updates = append(updates, u); return nil }, OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
		return provider.ToolResult{Text: "value"}, nil
	}})
	if err != nil || res.Text != "answer" || n.Load() != 3 {
		t.Fatalf("requests %d: %+v %v", n.Load(), res, err)
	}
	if len(updates) != 2 || updates[0].Stage != provider.CompactionStarted || updates[1].Stage != provider.CompactionCompleted || res.FinalSequence != 3 {
		t.Fatal(updates, res)
	}
	if c := res.Context; c == nil || c.UsedTokens != 265 || c.AutoCompactAt == nil || *c.AutoCompactAt != 12000 {
		t.Fatal(c)
	}
	adaptertest.CheckContext(t, p, r.SessionID, res)
}

func checkUsage(t *testing.T, u *provider.Usage, input, cache, out int64) {
	t.Helper()
	if u == nil || u.InputTokens == nil || u.CachedInputTokens == nil || u.OutputTokens == nil {
		t.Fatalf("missing usage %+v", u)
	}
	if *u.InputTokens != input || *u.CachedInputTokens != cache || *u.OutputTokens != out {
		t.Fatalf("usage %d/%d/%d", *u.InputTokens, *u.CachedInputTokens, *u.OutputTokens)
	}
}

func TestInterruptInference(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	started := make(chan struct{}, 1)
	disconnected := make(chan struct{}, 1)
	p := fixture(t, func(w http.ResponseWriter, r *http.Request, in inference) {
		if in.Input[len(in.Input)-1].Content[0].Text == "wait" {
			started <- struct{}{}
			select {
			case <-r.Context().Done():
				disconnected <- struct{}{}
			case <-ctx.Done():
			}
			return
		}
		emit(w, 90, message("ok"))
	})
	req := request("a")
	req.Input = "wait"
	req.Tools = nil
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := p.Run(child, req, provider.Handlers{}); done <- err }()
	select {
	case <-started:
	case err := <-done:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	select {
	case <-disconnected:
	case <-ctx.Done():
		t.Fatal("model request still active")
	}
	if _, err := p.Run(ctx, req, provider.Handlers{}); !errors.Is(err, ErrSessionLost) {
		t.Fatal(err)
	}
	other := request("b")
	other.Tools = nil
	if res, err := p.Run(ctx, other, provider.Handlers{}); err != nil || res.Text != "ok" {
		t.Fatal(res, err)
	}
}

func TestToolWaitAndSibling(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	var requests atomic.Int32
	p := fixture(t, func(w http.ResponseWriter, r *http.Request, in inference) {
		requests.Add(1)
		if in.Input[len(in.Input)-1].Content[0].Text == "other" {
			emit(w, 100, message("sibling"))
			return
		}
		emit(w, 100, call("held"))
	})
	req := request("a")
	started := make(chan struct{}, 1)
	h := provider.Handlers{OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
		started <- struct{}{}
		<-ctx.Done()
		return provider.ToolResult{}, ctx.Err()
	}}
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := p.Run(child, req, h); done <- err }()
	select {
	case <-started:
	case err := <-done:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := p.Run(ctx, req, h); !errors.Is(err, provider.ErrSessionBusy) {
		t.Fatal(err)
	}
	other := request("b")
	other.Tools = nil
	other.Input = "other"
	if res, err := p.Run(ctx, other, provider.Handlers{}); err != nil || res.Text != "sibling" {
		t.Fatal(res, err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	other.Model = "gpt-6-sol"
	if _, err := p.Run(ctx, other, provider.Handlers{}); !errors.Is(err, ErrConfigChanged) {
		t.Fatal(err)
	}
	if requests.Load() != 2 {
		t.Fatalf("unexpected request count %d", requests.Load())
	}
}

func TestWorkerDeathAfterSavingEffect(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	p := fixture(t, func(w http.ResponseWriter, r *http.Request, in inference) { emit(w, 100, call("recorded")) })
	req := request("actor")
	history := []provider.Item{provider.UserMessage{Text: req.Input}}
	var executed atomic.Int32
	h := provider.Handlers{
		OnEvent: func(ctx context.Context, e provider.Event) error {
			history = append(history, e.Item)
			if _, ok := e.Item.(provider.ToolFinished); ok {
				if err := p.srv.cmd.Process.Kill(); err != nil {
					return err
				}
				select {
				case <-p.srv.done:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		},
		OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
			executed.Add(1)
			return provider.ToolResult{Text: "saved"}, nil
		}}
	_, err := p.Run(ctx, req, h)
	adaptertest.CheckWorkerLoss(t, err, true)
	if !errors.Is(err, ErrWorkerLost) {
		t.Fatal("worker loss:", err)
	}
	if len(history) != 3 {
		t.Fatal("missing observed history")
	}
	p.Close()
	fresh := fixtureAt(t, p.profile.home, func(w http.ResponseWriter, r *http.Request, in inference) { t.Error("unexpected inference") })
	if _, err := fresh.Run(ctx, req, h); !errors.Is(err, ErrSessionLost) {
		t.Fatal("unsafe resume after worker death", err)
	}
	if executed.Load() != 1 {
		t.Fatal("repeated the tool")
	}
}

func TestSaveFailureAndClose(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	var requests atomic.Int32
	p := fixture(t, func(w http.ResponseWriter, r *http.Request, in inference) { requests.Add(1); emit(w, 100, call("a")) })
	failed := errors.New("store unavailable")
	var executed atomic.Int32
	h := provider.Handlers{
		OnEvent: func(_ context.Context, e provider.Event) error {
			if _, ok := e.Item.(provider.ToolFinished); ok {
				return failed
			}
			return nil
		},
		OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
			executed.Add(1)
			return provider.ToolResult{Text: "saved"}, nil
		},
	}
	if got, err := p.Run(ctx, request("a"), h); !errors.Is(err, failed) || !errors.Is(err, provider.ErrSessionLost) || got != (provider.Result{}) {
		t.Fatal(err)
	}
	started := make(chan struct{}, 1)
	h.OnToolCall = func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
		started <- struct{}{}
		<-ctx.Done()
		return provider.ToolResult{}, ctx.Err()
	}
	done := make(chan error, 1)
	go func() { _, err := p.Run(ctx, request("b"), h); done <- err }()
	select {
	case <-started:
	case err := <-done:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := p.Run(ctx, request("c"), h); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	if requests.Load() != 2 || executed.Load() != 1 {
		t.Fatal("unexpected retry")
	}
}

func TestDenialIsAToolResult(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	p := fixture(t, func(w http.ResponseWriter, r *http.Request, in inference) {
		last := in.Input[len(in.Input)-1]
		if last.Type == "function_call_output" {
			if last.CallID != "check" || last.Output != "Access denied" {
				t.Errorf("wrong failure %q", last.Output)
			}
			emit(w, 120, message("unavailable"))
			return
		}
		note := message("Checking.")
		note["phase"] = "commentary"
		emit(w, 100, note, call("check"))
	})
	var events []provider.Event
	req := request("x")
	req.RunID = "codex-test"
	result, err := p.Run(ctx, req, provider.Handlers{
		OnEvent: func(ctx context.Context, e provider.Event) error { events = append(events, e); return nil },
		OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
			return provider.ToolResult{Text: "Access denied", IsError: true}, nil
		},
	})
	if err != nil || result.Text != "unavailable" || len(events) != 4 {
		t.Fatal(result, err, events)
	}
	if result.RunID != req.RunID || result.FinalSequence != 4 || events[3].RunID != req.RunID || events[3].Sequence != 4 {
		t.Fatal(result, events)
	}
	if events[0].Item != (provider.AssistantMessage{Text: "Checking."}) || !events[2].Item.(provider.ToolFinished).Result.IsError {
		t.Fatal(events)
	}
}

func TestEmptyProfile(t *testing.T) {
	needCLI(t)
	o := Options{Profile: provider.Profile{AccountID: "test", Home: t.TempDir()}}
	if p, err := New(t.Context(), o); !errors.Is(err, provider.ErrNotSignedIn) || p != nil {
		t.Fatal("accepted unsigned profile", err)
	}
	a, err := NewAuthenticator(o)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if _, err := a.Status(t.Context()); !errors.Is(err, provider.ErrNotSignedIn) {
		t.Fatal(err)
	}
	if err := a.SignOut(t.Context()); !errors.Is(err, provider.ErrNotSignedIn) {
		t.Fatal(err)
	}
}

func checkLookupOnly(t *testing.T, in inference) {
	t.Helper()
	var names []string
	var collect func([]wireTool)
	collect = func(tools []wireTool) {
		for _, tool := range tools {
			if tool.Type == "namespace" {
				collect(tool.Tools)
			} else {
				names = append(names, tool.Name)
			}
		}
	}
	collect(in.Tools)
	instructions := in.Instructions
	for _, it := range in.Input {
		collect(it.Tools)
		if it.Role == "developer" {
			for _, part := range it.Content {
				instructions += part.Text
			}
		}
	}
	if len(names) != 1 || names[0] != "lookup" || instructions != "Use the lookup tool." {
		t.Errorf("unexpected prompt/tools %q %v", instructions, names)
	}
}

func TestExecutionCatalog(t *testing.T) {
	needCLI(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	home := t.TempDir()
	respond := func(w http.ResponseWriter, r *http.Request, in inference) {
		checkLookupOnly(t, in)
		last := in.Input[len(in.Input)-1]
		if last.Role == "user" {
			emit(w, 100, call("id-"+last.Content[0].Text))
			return
		}
		if last.Type != "function_call_output" || last.Output != "observed" {
			t.Error("tool outcome absent")
		}
		emit(w, 120, message("done"))
	}
	var calls atomic.Int32
	h := provider.Handlers{OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
		calls.Add(1)
		return provider.ToolResult{Text: "observed"}, nil
	}}
	for _, prompt := range []string{"start", "resume"} {
		p := fixtureAt(t, home, respond)
		for _, m := range executionModels {
			req := request(m.name)
			req.Model = m.name
			req.Input = prompt
			result, err := p.Run(ctx, req, h)
			if err != nil || result.Text != "done" {
				t.Fatalf("%s %s: %v", m.name, prompt, err)
			}
			checkUsage(t, result.Usage, 220, 110, 10)
		}
		p.Close()
	}
	if int(calls.Load()) != len(executionModels)*2 {
		t.Fatal(calls.Load())
	}
}

func TestProfileDriftBlocksRun(t *testing.T) {
	needCLI(t)
	ctx := t.Context()
	for _, file := range []string{"config.toml", ".core/models.json"} {
		t.Run(file, func(t *testing.T) {
			home := t.TempDir()
			p := fixtureAt(t, home, func(w http.ResponseWriter, r *http.Request, in inference) {
				t.Error("inference must not start")
				w.WriteHeader(400)
			})
			path := filepath.Join(home, file)
			if err := os.WriteFile(path, []byte("changed"), 0600); err != nil {
				t.Fatal(err)
			}
			req := request("A")
			req.Tools = nil
			if _, err := p.Run(ctx, req, provider.Handlers{}); !errors.Is(err, ErrIsolation) {
				t.Fatalf("modified %s: %v", file, err)
			}
			p.Close()
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if _, err := open(ctx, Options{Profile: provider.Profile{AccountID: "test", Home: home}}, "fixture"); !errors.Is(err, ErrIsolation) {
				t.Fatalf("missing %s: %v", file, err)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("managed files silently regenerated")
			}
		})
	}
}

func TestNativeToolsUnavailable(t *testing.T) {
	needCLI(t)
	for _, name := range []string{"exec_command", "view_image", "update_plan", "spawn_agent", "request_user_input", "exec", "apply_patch"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			var responses atomic.Int32
			p := fixture(t, func(w http.ResponseWriter, r *http.Request, in inference) {
				if responses.Add(1) == 1 {
					item := obj{"type": "function_call", "name": name, "arguments": "{}", "call_id": "probe"}
					if name == "apply_patch" {
						item = obj{"type": "custom_tool_call", "name": name, "input": "invalid", "call_id": "probe"}
					}
					emit(w, 100, item)
					return
				}
				last := in.Input[len(in.Input)-1]
				if last.CallID != "probe" || !strings.Contains(last.Output, "unsupported") {
					t.Errorf("%s not rejected: %s", name, last.Output)
				}
				emit(w, 120, message("ok"))
			})
			req := request("a")
			req.Tools = nil
			if _, err := p.Run(ctx, req, provider.Handlers{}); err != nil {
				t.Fatal(err)
			}
			if responses.Load() != 2 {
				t.Fatal("missing rejection")
			}
		})
	}
}

func TestResumeRejectsChangedTools(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	var count atomic.Int32
	answer := func(w http.ResponseWriter, r *http.Request, in inference) {
		count.Add(1)
		emit(w, 100, message("first"))
	}
	p := fixtureAt(t, home, answer)
	req := request("compatibility")
	h := provider.Handlers{OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
		return provider.ToolResult{}, errors.New("unexpected tool")
	}}
	if _, err := p.Run(ctx, req, h); err != nil {
		t.Fatal(err)
	}
	p.Close()
	q := fixtureAt(t, home, answer)
	req.Tools[0].Description = "changed"
	if _, err := q.Run(ctx, req, h); !errors.Is(err, ErrConfigChanged) {
		t.Fatal("changed tool set accepted", err)
	}
	req.Tools = nil
	if _, err := q.Run(ctx, req, h); !errors.Is(err, ErrConfigChanged) {
		t.Fatal("tool removal ignored", err)
	}
	if count.Load() != 1 {
		t.Fatal("incompatible resume contacted model")
	}
}

func TestLifecycle(t *testing.T) {
	needCLI(t)
	opts := provider.RuntimeOptions{MaxConcurrentRuns: 1}
	home := t.TempDir()
	respond := func(w http.ResponseWriter, r *http.Request, in inference) {
		for _, it := range in.Input {
			if it.Type == "function_call_output" {
				emit(w, 120, message("done"))
				return
			}
		}
		emit(w, 100, call("wait"))
	}
	adaptertest.Lifecycle(t, func() adaptertest.Provider {
		return fixtureWithOptions(t, Options{Profile: provider.Profile{Home: home}, Runtime: opts}, respond)
	}, request("session"))
}

func TestCrashRecovery(t *testing.T) {
	needCLI(t)
	adaptertest.Crash(t, request("crash"), func(t *testing.T, first bool) (string, func() int32) {
		var n atomic.Int32
		url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
			n.Add(1)
			last := in.Input[len(in.Input)-1]
			if len(last.Content) > 0 && last.Content[0].Text == "run" {
				emit(w, 100, call("t1"))
				return
			}
			emit(w, 120, message("answer"))
		})
		return url, n.Load
	}, func(t *testing.T, home, url string) adaptertest.Provider {
		return openFixture(t, Options{Profile: provider.Profile{Home: home}}, url)
	}, "adopt")
}

func TestInspectCompleted(t *testing.T) {
	needCLI(t)
	var n atomic.Int32
	home := t.TempDir()
	open := func() adaptertest.Provider {
		return fixtureAt(t, home, func(w http.ResponseWriter, r *http.Request, in inference) {
			if n.Add(1) == 1 {
				emit(w, 100, call("sample"))
				return
			}
			emit(w, 120, message("answer"))
		})
	}
	adaptertest.CompletedInspection(t, open, request("inspect"), filepath.Join(home, ".core", "sessions.json"), n.Load)
}

func TestInspectMissingThread(t *testing.T) {
	p := fixture(t, func(w http.ResponseWriter, r *http.Request, in inference) { t.Error("unexpected inference") })
	if _, err := p.CreateSession(t.Context(), provider.SessionConfig{ID: "session", Model: "gpt-6.3-astra"}); err != nil {
		t.Fatal(err)
	}
	b := binding{Thread: checkpoint.UUID(), Config: digest([]byte("test"))}
	b.Begin("pending", time.Now(), checkpoint.UUID())
	if err := p.profile.record(digest([]byte("session")), b); err != nil {
		t.Fatal(err)
	}
	report, err := p.InspectRecovery(t.Context(), "session")
	if err != nil || report.NativeState != provider.NativeRunUnknown || report.CanRollback || report.CanAdopt || len(report.Items) != 0 {
		t.Fatalf("%+v %v", report, err)
	}
}

func TestCheckpointCorruption(t *testing.T) {
	home := t.TempDir()
	var n atomic.Int32
	url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, _ inference) { n.Add(1); emit(w, 100, message("answer")) })
	adaptertest.Corruption(t, request("corrupt"), filepath.Join(home, ".core", "sessions.json"), true, func() (adaptertest.Provider, error) {
		return tryFixture(t, Options{Profile: provider.Profile{Home: home}}, url)
	})
	if n.Load() != 1 {
		t.Fatal("unexpected model call")
	}
}

func TestToolImages(t *testing.T) {
	needCLI(t)
	for _, label := range []string{"saved", ""} {
		t.Run("label="+label, func(t *testing.T) {
			home := t.TempDir()
			images := []provider.Image{adaptertest.Swatches(false), adaptertest.Swatches(true)}
			var n atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/responses" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if n.Add(1) == 1 {
					emit(w, 100, call("sample"))
					return
				}
				var in struct {
					Input []struct {
						Type   string
						Output json.RawMessage
					}
				}
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
					t.Error(err)
				}
				found := false
				for _, item := range in.Input {
					if item.Type != "function_call_output" {
						continue
					}
					var blocks []struct {
						Type, Text string
						URL        string `json:"image_url"`
					}
					if err := json.Unmarshal(item.Output, &blocks); err != nil {
						t.Error(err)
						continue
					}
					if label != "" {
						if len(blocks) == 0 || blocks[0].Type != "input_text" || blocks[0].Text != label {
							t.Error("missing result text")
							continue
						}
						blocks = blocks[1:]
					}
					if len(blocks) != len(images) {
						t.Error("wrong number of tool images")
						continue
					}
					for i, im := range images {
						if blocks[i].Type != "input_image" || blocks[i].URL != imageURL(im) {
							t.Errorf("incorrect image at %d", i)
						}
					}
					found = true
				}
				if !found {
					t.Error("missing tool output")
				}
				emit(w, 120, message("answer"))
			}))
			defer api.Close()
			open := func() adaptertest.Provider {
				return openFixture(t, Options{Profile: provider.Profile{Home: home}}, api.URL)
			}
			adaptertest.InspectToolResult(t, open, request("inspect"), filepath.Join(home, ".core", "sessions.json"), n.Load, provider.ToolResult{Text: label, Images: images})
		})
	}
}

// Plain app-server input is not the interactive CLI's command line.
func TestLiteralPrompt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(path, []byte("not-for-inference"), 0600); err != nil {
		t.Fatal(err)
	}
	text := "/compact @" + path
	p := fixture(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
		var found bool
		for _, item := range in.Input {
			for _, part := range item.Content {
				if strings.Contains(part.Text, "not-for-inference") {
					t.Error("file mention was expanded")
				}
				if item.Role == "user" && part.Text == text {
					found = true
				}
			}
		}
		if !found {
			t.Error("missing literal prompt")
		}
		emit(w, 100, message("literal"))
	})
	req := request("literal")
	req.Input, req.Tools = text, nil
	res, err := p.Run(t.Context(), req, provider.Handlers{})
	if err != nil || res.Text != "literal" {
		t.Fatal("prompt not delivered", err)
	}
}

// LoopFixture is the model endpoint for the cross-package adoption test.
func LoopFixture(t *testing.T, two, steer bool) func(context.Context, provider.Profile) (provider.Provider, error) {
	url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
		for _, i := range in.Input {
			if i.Type == "function_call_output" {
				emit(w, 20, message("answer"))
				return
			}
		}
		if two {
			emit(w, 10, call("one"), call("two"))
		} else {
			emit(w, 10, call("one"))
		}
	})
	return func(_ context.Context, prof provider.Profile) (provider.Provider, error) {
		p, err := tryFixture(t, Options{Profile: prof}, url)
		if err != nil {
			return nil, err
		}
		return p.Provider, nil
	}
}
