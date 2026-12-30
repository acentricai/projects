//go:build live

package antigravity

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	mathrand "math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
	"github.com/acentricai/projects/core/internal/provider/internal/session"
)

func example(key string) adapter.Request {
	return adapter.Request{SessionID: key + "-" + rand.Text(), AccountID: "live", Model: "gemini-4-neon",
		Instructions: "Use the exact label returned by the lookup tool. Reply with just the label.",
		Input:        "Call mcp_app_lookup once with key 1. Return the exact label, nothing else.",
		Tools:        []provider.Tool{{Name: "lookup", Description: "Look up the label by key", InputSchema: json.RawMessage(`{"type":"object","properties":{"key":{"type":"integer"}},"required":["key"],"additionalProperties":false}`)}}}
}

// Use only a dedicated private profile, signed in as account label "live".
// This consumes allowance and leaves native sessions and checkpoints there.
func liveProvider(t *testing.T) fixtureProvider {
	t.Helper()
	home := os.Getenv("AGY_LIVE_HOME")
	if home == "" {
		t.Skip("set AGY_LIVE_HOME to a dedicated signed-in profile")
	}
	return openFixture(t, Options{Profile: provider.Profile{Home: home, AccountID: "live"}})
}

func TestLiveAuthCancel(t *testing.T) {
	if os.Getenv("AGY_LIVE_HOME") == "" {
		t.Skip("requires live opt-in")
	}
	ctx := t.Context()
	a, err := NewAuthenticator(Options{Profile: provider.Profile{Home: t.TempDir(), AccountID: "live"}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	c, err := a.StartSignIn(ctx)
	if err != nil || c.Flow != provider.SignInCode || c.URL == "" {
		t.Fatal("missing login challenge", err)
	}
	if err := a.CancelSignIn(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Status(ctx); !errors.Is(err, provider.ErrNotSignedIn) {
		t.Fatal("unexpected login status", err)
	}
}

func TestLiveMetadata(t *testing.T) {
	ctx := t.Context()
	p := liveProvider(t)
	a, err := p.Account(ctx)
	if err != nil || a.ID != "live" || a.Provider != "antigravity" {
		t.Fatal("account", err)
	}
	catalog, err := p.Models(ctx)
	if err != nil {
		t.Fatal(err)
	}
	model := example("probe").Model
	if _, ok := catalog.Find(model); !ok {
		t.Fatal("test model unavailable")
	}
	if err := p.ValidateSettings(ctx, model, provider.Settings{}); err != nil {
		t.Fatal(err)
	}
	l, err := p.Limits(ctx)
	if err != nil || l.AccountID != a.ID || l.CheckedAt.IsZero() || (len(l.Windows) == 0) != (l.Unavailable != "") {
		t.Fatal("unexpected limits", err)
	}
	t.Logf("%d models; %d quota windows, %d matching", len(catalog), len(l.Windows), len(l.ForModel(model)))
}

func TestLiveAntigravity(t *testing.T) {
	ctx := t.Context()
	p := liveProvider(t)
	label := "blue-" + rand.Text()[:10]
	var calls atomic.Int32
	h := provider.Handlers{OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
		if c.Name != "lookup" || c.ID == "" || string(c.Arguments) != `{"key":1}` || calls.Add(1) != 1 {
			return provider.ToolResult{}, errors.New("unexpected tool")
		}
		return provider.ToolResult{Text: label}, nil
	}}
	req := example("a")
	check := func() {
		t.Helper()
		var last string
		h.OnEvent = func(_ context.Context, e provider.Event) error {
			if v, ok := e.Item.(provider.AssistantMessage); ok {
				last = v.Text
			}
			return nil
		}
		res, err := p.Run(ctx, req, h)
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(res.Text) != label || last != res.Text || calls.Load() != 1 {
			t.Fatalf("wrong synthetic result, calls=%d", calls.Load())
		}
		s, err := p.SessionStatus(ctx, req.SessionID)
		if err != nil || s.LastCommitted == nil || s.LastCommitted.RunID != res.RunID || s.LastCommitted.FinalSequence != res.FinalSequence || !reflect.DeepEqual(s.LastCommitted.Usage, res.Usage) || s.Interrupted != nil {
			t.Fatal("incorrect completion receipt", err)
		}
		u := res.Usage
		if u == nil || u.InputTokens == nil || u.OutputTokens == nil || u.CachedInputTokens == nil {
			t.Fatal("missing usage")
		}
		t.Logf("input=%d cache=%d output=%d", *u.InputTokens, *u.CachedInputTokens, *u.OutputTokens)
	}
	check()
	p.Close()
	p = liveProvider(t)
	req.Input = "Without using tools, repeat the earlier exact label and nothing else."
	check()
	req.Input = "Call mcp_app_lookup now with key 2 for a replacement label."
	req.RunID = "interrupted-live"
	refused := errors.New("application stopped")
	_, err := p.Run(ctx, req, provider.Handlers{OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
		return provider.ToolResult{}, refused
	}})
	if !errors.Is(err, refused) {
		t.Fatal("missing application error", err)
	}
	p.Close()
	p = liveProvider(t)
	if s, err := p.SessionStatus(ctx, req.SessionID); err != nil || s.Interrupted == nil || s.Interrupted.RunID != req.RunID || s.LastCommitted == nil {
		t.Fatal("lost interruption receipt", err)
	}
	if _, err := p.Run(ctx, req, h); !errors.Is(err, ErrSessionLost) {
		t.Fatal("interruption was not blocked", err)
	}
	report, err := p.InspectRecovery(ctx, req.SessionID)
	if err != nil || report.RunID != req.RunID || !report.CanRollback || report.CanAdopt {
		t.Fatal("unexpected recovery report", report.NativeState, err)
	}
	t.Logf("native history %s, %d visible items", report.NativeState, len(report.Items))
	if len(report.Items) > 0 && report.Items[0] != (provider.UserMessage{Text: req.Input}) {
		t.Fatal("inspected the wrong prompt")
	}
	if err := p.Rollback(ctx, req.SessionID); err != nil {
		t.Fatal("rollback", err)
	}
	p.Close()
	p = liveProvider(t)
	req.RunID = ""
	req.Input = "Repeat the earlier label only without using any tools."
	check()
}

func TestLiveDelayed(t *testing.T) {
	if os.Getenv("PROVIDER_AGY_DELAYED") != "1" {
		t.Skip("opt in to the extended test")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := liveProvider(t)
	started := make(chan struct{})
	done := make(chan error, 1)
	label := "long-" + rand.Text()[:10]
	var calls atomic.Int32
	h := provider.Handlers{OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
		if calls.Add(1) != 1 {
			return provider.ToolResult{}, errors.New("duplicate call")
		}
		close(started)
		select {
		case <-time.After(195 * time.Second):
			return provider.ToolResult{Text: label}, nil
		case <-ctx.Done():
			return provider.ToolResult{}, ctx.Err()
		}
	}}
	r := example("long")
	go func() {
		res, err := p.Run(ctx, r, h)
		if err == nil && strings.TrimSpace(res.Text) != label {
			err = errors.New("wrong delayed result")
		}
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatal("tool did not start", err)
	}
	t.Log("holding tool for 195 seconds")
	if _, err := p.Run(ctx, r, h); !errors.Is(err, provider.ErrSessionBusy) {
		t.Fatal(err)
	}
	sibling := example("other")
	sibling.Tools = nil
	sibling.Model = "gemini-4-hydrogen"
	sibling.Input = "Reply with exactly teal-147."
	sibling.Instructions = "Give only the requested text."
	if res, err := p.Run(ctx, sibling, provider.Handlers{}); err != nil || strings.TrimSpace(res.Text) != "teal-147" {
		t.Fatal("sibling failed", err)
	}
	t.Log("sibling completed")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Simulate a missing commit with a fully persisted native turn.
func TestLiveInspectReplay(t *testing.T) {
	ctx := t.Context()
	p := liveProvider(t)
	req := example("read")
	if os.Getenv("PROVIDER_HANDOFF_LIVE") == "1" {
		req.Handoff = adaptertest.Prepare(t, p, req)
	}
	path := filepath.Join(filepath.Dir(p.work), session.Digest(req.SessionID)+".json")
	var pending []byte
	result, err := p.Run(ctx, req, provider.Handlers{
		OnEvent: func(context.Context, provider.Event) error {
			var err error
			pending, err = os.ReadFile(path)
			return err
		},
		OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
			return provider.ToolResult{Text: "blue"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pending, 0600); err != nil {
		t.Fatal(err)
	}
	p = liveProvider(t)
	report, err := p.InspectRecovery(ctx, req.SessionID)
	if err != nil || report.RunID != result.RunID || report.NativeState != provider.NativeRunUnknown || report.CanAdopt || !report.ItemsPartial || !report.CanRollback {
		t.Fatal("unexpected report", err)
	}
	items := report.Items
	var tool bool
	for _, item := range items {
		if call, ok := item.(provider.ToolCall); ok && call.Name == "lookup" && call.ID != "" && string(call.Arguments) == `{"key":1}` {
			tool = true
		}
	}
	if !tool {
		t.Fatal("missing application tool call")
	}
	if len(items) < 2 || items[0] != (provider.UserMessage{Text: req.Input}) || items[len(items)-1] != (provider.AssistantMessage{Text: result.Text}) {
		t.Fatal("missing visible history")
	}
	ack := provider.Adoption{RunID: result.RunID, EvidenceID: "unverified", FinalSequence: result.FinalSequence, Reconciled: true}
	if _, err := p.Adopt(ctx, req.SessionID, ack); !errors.Is(err, provider.ErrCannotAdopt) {
		t.Fatal("unverified adoption", err)
	}
	if s, err := p.SessionStatus(ctx, req.SessionID); err != nil || s.State != provider.SessionRecoveryRequired {
		t.Fatal("lost pending attempt", err)
	}
}

func TestLiveInferenceSteer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	p := liveProvider(t)
	r := example("inference")
	r.Instructions = "Follow user requests exactly. Use lookup only if specifically requested."
	key := mathrand.IntN(80000) + 10000
	r.Input = fmt.Sprintf("Remember lookup key %d. Reply with only FIRST. No tool calls.", key)
	label := "live-" + rand.Text()[:8]
	var calls atomic.Int32
	var events []provider.Event
	var result provider.Result
	var runErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		result, runErr = p.Run(ctx, r, provider.Handlers{
			OnEvent: func(_ context.Context, e provider.Event) error { events = append(events, e); return nil },
			OnToolCall: func(_ context.Context, c provider.ToolCall) (provider.ToolResult, error) {
				if calls.Add(1) != 1 || c.Name != "lookup" || string(c.Arguments) != fmt.Sprintf(`{"key":%d}`, key) {
					return provider.ToolResult{}, errors.New("unexpected call")
				}
				return provider.ToolResult{Text: label}, nil
			}})
	}()
	for {
		s, err := p.SessionStatus(ctx, r.SessionID)
		if err == nil && s.RunRef != nil {
			_, err = p.Steer(ctx, provider.SteerRequest{Run: *s.RunRef, MessageID: "add", Text: "Now call mcp_app_lookup once with the key from my first message and reply with only its exact label."})
			if err != nil {
				t.Fatal(err)
			}
			break
		}
		select {
		case <-done:
			t.Fatal("finished before steering", runErr)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
	<-done
	var recorded bool
	for _, e := range events {
		t.Log(e.Kind())
		if m, ok := e.Item.(provider.AssistantMessage); ok && !recorded && strings.TrimSpace(m.Text) == "FIRST" {
			t.Fatal("the original answer finished before the steer")
		}
		if e.Kind() == provider.KindSteerMessage {
			recorded = true
		}
		if e.Kind() == provider.KindToolCall && !recorded {
			t.Fatal("steered tool executed out of order")
		}
	}
	if runErr != nil || !recorded || calls.Load() != 1 || !strings.Contains(result.Text, label) {
		t.Fatal("steered tool", runErr, calls.Load())
	}
	p.Close()
	p = liveProvider(t)
	r.Input = "Repeat the last exact label without tools."
	result, err := p.Run(ctx, r, provider.Handlers{OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
		return provider.ToolResult{}, errors.New("unexpected replay")
	}})
	if err != nil || !strings.Contains(result.Text, label) {
		t.Fatal("restart", err)
	}
}

// A synthetic lookup and a steer each supply half of the expected answer.
// The first answer after the result must already incorporate both.
func TestLiveToolSteer(t *testing.T) { liveToolSteer(t, "", "") }

// Run with a dedicated signed-in test profile:
// AGY_LIVE_HOME=/path/to/profile go test -tags live -count=1 -run '^TestLiveLiteralCommands$' ./core/internal/provider/antigravity
// The first prompt must reach inference, the steer must change the answer,
// and native ACP replay must account for both original messages.
func TestLiveLiteralCommands(t *testing.T) {
	liveToolSteer(t, "/plan and /learn are literal examples. GET /usage 200 OK.\n", "/compact is a literal example.\n")
}

func liveToolSteer(t *testing.T, first, correction string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	p := liveProvider(t)
	r := example("tool-steer")
	r.Instructions = "Follow the latest user request. Keep answers short, no explanations."
	r.Input = first + "Call mcp_app_lookup once with key 1. Reply with just the returned label. No commentary."
	label, suffix := "blue-"+rand.Text()[:7], "-"+rand.Text()[:5]
	var events []provider.Event
	var calls atomic.Int32
	res, err := p.Run(ctx, r, provider.Handlers{
		OnEvent: func(_ context.Context, e provider.Event) error {
			events = append(events, e)
			return nil
		},
		OnToolCall: func(ctx context.Context, call provider.ToolCall) (provider.ToolResult, error) {
			if calls.Add(1) != 1 || call.Name != "lookup" || string(call.Arguments) != `{"key":1}` {
				return provider.ToolResult{}, errors.New("unexpected lookup")
			}
			s, err := p.SessionStatus(ctx, r.SessionID)
			if err != nil || s.RunRef == nil {
				return provider.ToolResult{}, provider.ErrStaleRun
			}
			receipt, err := p.Steer(ctx, provider.SteerRequest{Run: *s.RunRef, MessageID: "revise", Text: correction + "Change the answer. Append " + suffix + " to the lookup result. Reply with only the combined text. Do not call any more tools."})
			if err != nil {
				return provider.ToolResult{}, err
			}
			if receipt.State != provider.SteerPending {
				return provider.ToolResult{}, errors.New("expected pending steer")
			}
			return provider.ToolResult{Text: label}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	n := len(events)
	if calls.Load() != 1 || n < 4 || events[n-3].Kind() != provider.KindToolFinished || events[n-2].Kind() != provider.KindSteerMessage || events[n-1].Kind() != provider.KindAssistantMessage || strings.TrimSpace(res.Text) != label+suffix {
		t.Fatal("unexpected tool, steer or answer ordering")
	}
}

func TestLiveImages(t *testing.T) {
	p := liveProvider(t)
	adaptertest.LiveImages(t, p, example("image"), "mcp_app_lookup")
}

func TestLiveToolImages(t *testing.T) {
	p := liveProvider(t)
	adaptertest.LiveToolImages(t, p, example("image"), "mcp_app_lookup")
}
