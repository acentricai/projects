//go:build live

package claude

import (
	"context"
	"crypto/rand"
	"errors"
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

// This test uses the default Claude subscription. Synthetic data only.
func TestLiveClaude(t *testing.T) {
	if os.Getenv("PROVIDER_CLAUDE_LIVE") != "1" {
		t.Skip("set PROVIDER_CLAUDE_LIVE=1 to consume subscription allowance")
	}
	ctx := t.Context()
	opts := Options{Profile: provider.Profile{Home: t.TempDir(), AccountID: "demo", Mode: provider.ProfileDevice}}
	start := func() *testProvider {
		p, err := New(ctx, opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { p.Close() })
		return p
	}
	p := start()
	label := "blue-" + rand.Text()[:10]
	other := "green-" + rand.Text()[:10]
	req := example("live", "Call lookup once with key 1. Reply only with the exact label it returns.")
	var calls int
	h := provider.Handlers{OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
		calls++
		if calls != 1 || c.Name != "lookup" || string(c.Arguments) != `{"key":1}` {
			return provider.ToolResult{}, errors.New("unexpected tool request")
		}
		return provider.ToolResult{Text: label}, nil
	}}
	run := func(r adapter.Request, expected string, h provider.Handlers) {
		t.Helper()
		var last string
		h.OnEvent = func(_ context.Context, e provider.Event) error {
			if m, ok := e.Item.(provider.AssistantMessage); ok {
				last = m.Text
			}
			return nil
		}
		res, err := p.Run(ctx, r, h)
		if err != nil {
			t.Fatal(err)
		}
		if res.Text != last || strings.TrimSpace(res.Text) != expected {
			t.Fatal("missing or wrong synthetic label")
		}
		s, err := p.SessionStatus(ctx, r.SessionID)
		if err != nil || s.LastCommitted == nil || s.LastCommitted.RunID != res.RunID || s.LastCommitted.FinalSequence != res.FinalSequence || !reflect.DeepEqual(s.LastCommitted.Usage, res.Usage) || s.Interrupted != nil {
			t.Fatal("incorrect completion receipt", err)
		}
		u := res.Usage
		if u == nil || u.InputTokens == nil || u.OutputTokens == nil || u.CachedInputTokens == nil {
			t.Fatal("missing usage")
		}
		t.Logf("input=%d cache reads=%d output=%d", *u.InputTokens, *u.CachedInputTokens, *u.OutputTokens)
	}
	run(req, label, h)
	if calls != 1 {
		t.Fatal("missing lookup")
	}
	sibling := example("independent", "Reply with exactly "+other)
	sibling.Tools = nil
	run(sibling, other, provider.Handlers{})
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p = start()
	req.Input = "Without using any tools, repeat the exact label from the earlier lookup. Nothing else."
	run(req, label, h)
	// Abort at a real tool request, before dispatching any external effect.
	req.RunID = "interrupted-live"
	refused := errors.New("application stopped")
	req.Input = "Call lookup once with key 2 to fetch the replacement label."
	_, err := p.Run(ctx, req, provider.Handlers{OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
		if c.Name != "lookup" {
			return provider.ToolResult{}, errors.New("unknown tool")
		}
		return provider.ToolResult{}, refused
	}})
	if !errors.Is(err, refused) {
		t.Fatalf("wanted application error, got %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p = start()
	if s, err := p.SessionStatus(ctx, req.SessionID); err != nil || s.Interrupted == nil || s.Interrupted.RunID != req.RunID || s.LastCommitted == nil {
		t.Fatal("lost interruption receipt", err)
	}
	if _, err := p.Run(ctx, req, h); !errors.Is(err, ErrSessionLost) {
		t.Fatal("interrupted session not blocked", err)
	}
	report, err := p.InspectRecovery(ctx, req.SessionID)
	if err != nil || report.RunID != req.RunID || !report.CanRollback || report.CanAdopt || report.CanRestore {
		t.Fatal("unexpected recovery report", report.NativeState, err)
	}
	t.Logf("native history %s, %d visible items", report.NativeState, len(report.Items))
	if len(report.Items) > 0 && report.Items[0] != (provider.UserMessage{Text: req.Input}) {
		t.Fatal("inspected the wrong prompt")
	}
	if err := p.Rollback(ctx, "live"); err != nil {
		t.Fatal(err)
	}
	req.RunID = ""
	req.Input = "Repeat just the earlier label, exactly. Do not call tools."
	run(req, label, h)
}

// Keep the real transcript but put back the pre-commit marker in this
// disposable SDK profile to simulate a crash after native completion.
func TestLiveAdoption(t *testing.T) {
	if os.Getenv("PROVIDER_CLAUDE_LIVE") != "1" {
		t.Skip("opt in with PROVIDER_CLAUDE_LIVE=1")
	}
	ctx := t.Context()
	opts := Options{Profile: provider.Profile{Home: t.TempDir(), AccountID: "demo", Mode: provider.ProfileDevice}}
	open := func() *testProvider {
		p, err := New(ctx, opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { p.Close() })
		return p
	}
	p := open()
	r := example("adopt", "Call lookup once with key 1. Give only the exact label it returns.")
	path := filepath.Join(filepath.Dir(p.work()), session.Digest(r.SessionID)+".json")
	label := "blue-" + rand.Text()[:10]
	var pending []byte
	var calls atomic.Int32
	h := provider.Handlers{
		OnToolCall: func(_ context.Context, c provider.ToolCall) (provider.ToolResult, error) {
			if c.Name != "lookup" || calls.Add(1) != 1 {
				return provider.ToolResult{}, errors.New("unexpected call")
			}
			return provider.ToolResult{Text: label}, nil
		},
		OnEvent: func(_ context.Context, e provider.Event) error {
			if _, ok := e.Item.(provider.AssistantMessage); ok {
				var err error
				pending, err = os.ReadFile(path)
				return err
			}
			return nil
		},
	}
	original, err := p.Run(ctx, r, h)
	if err != nil || len(pending) == 0 || strings.TrimSpace(original.Text) != label || calls.Load() != 1 {
		t.Fatal("original completion", err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pending, 0600); err != nil {
		t.Fatal(err)
	}
	p = open()
	report, err := p.InspectRecovery(ctx, r.SessionID)
	if err != nil || report.RunID != original.RunID || !report.CanAdopt || len(report.Items) < 4 {
		t.Fatal("candidate", report.NativeState, len(report.Items), err)
	}
	got, err := p.Adopt(ctx, r.SessionID, provider.Adoption{RunID: report.RunID, EvidenceID: report.EvidenceID, FinalSequence: original.FinalSequence, Reconciled: true})
	if err != nil || got.Text != original.Text || got.FinalSequence != original.FinalSequence || got.Usage != nil {
		t.Fatal("adoption", err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p = open()
	r.Input = "Without any tools, repeat only the label from the earlier lookup."
	h.OnEvent = nil
	follow, err := p.Run(ctx, r, h)
	if err != nil || strings.TrimSpace(follow.Text) != label || calls.Load() != 1 {
		t.Fatal("adopted follow-up", err)
	}
}

// Hosted smoke test. TestSteerInference separately observes cancellation
// on the wire with the same SDK and a controlled Messages endpoint.
func TestLiveInferenceSteer(t *testing.T) {
	if os.Getenv("PROVIDER_STEER_LIVE") != "1" {
		t.Skip("opt in with PROVIDER_STEER_LIVE=1")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	p, err := New(ctx, Options{Profile: provider.Profile{Home: t.TempDir(), AccountID: "demo", Mode: provider.ProfileDevice}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	r := example("inference", "Write a short paragraph about the history of sundials.")
	r.Tools = nil
	label := "sun-" + rand.Text()[:8]
	edit := provider.SteerRequest{MessageID: "edit", Text: "Replace the paragraph. Reply with only this exact label: " + label}
	var events []provider.Event
	var result provider.Result
	var runErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		result, runErr = p.Run(ctx, r, provider.Handlers{OnEvent: func(_ context.Context, e provider.Event) error { events = append(events, e); return nil }})
	}()
	defer func() { cancel(); <-done }()
	for {
		s, err := p.SessionStatus(ctx, r.SessionID)
		if err == nil && s.RunRef != nil {
			edit.Run = *s.RunRef
			break
		}
		select {
		case <-done:
			t.Fatal("run ended before steering", runErr)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	// Let the native command reach inference. The local test uses an exact
	// request boundary, which the hosted endpoint does not expose.
	select {
	case <-done:
		t.Fatal("run ended before steering", runErr)
	case <-time.After(350 * time.Millisecond):
	}
	if _, err := p.Steer(ctx, edit); err != nil {
		t.Fatal(err)
	}
	<-done
	if runErr != nil {
		t.Fatal(runErr)
	}
	n := len(events)
	if n < 2 || events[n-2].Item != (provider.SteerMessage{MessageID: edit.MessageID, Text: edit.Text}) || events[n-1].Kind() != provider.KindAssistantMessage || strings.TrimSpace(result.Text) != label {
		t.Fatal("missing steer or incorrect final answer")
	}
}

func TestLiveImages(t *testing.T) {
	if os.Getenv("PROVIDER_IMAGES_LIVE") != "1" {
		t.Skip("opt in with PROVIDER_IMAGES_LIVE=1")
	}
	p, err := New(t.Context(), Options{Profile: provider.Profile{Home: t.TempDir(), AccountID: "demo", Mode: provider.ProfileDevice}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	adaptertest.LiveImages(t, p, example("image", "prompt"), "mcp__app__lookup")
}

func TestLiveToolImages(t *testing.T) {
	if os.Getenv("PROVIDER_IMAGES_LIVE") != "1" {
		t.Skip("opt in with PROVIDER_IMAGES_LIVE=1")
	}
	p, err := New(t.Context(), Options{Profile: provider.Profile{Home: t.TempDir(), AccountID: "demo", Mode: provider.ProfileDevice}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	adaptertest.LiveToolImages(t, p, example("image", "prompt"), "mcp__app__lookup")
}
