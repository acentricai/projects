//go:build live

package codex

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

// liveProvider uses a real subscription, with synthetic data only. The profile
// must be a private directory that is signed in and that no Core uses.
func liveProvider(t *testing.T, ctx context.Context) *testProvider {
	t.Helper()
	home := os.Getenv("CODEX_LIVE_HOME")
	if home == "" {
		t.Skip("set CODEX_LIVE_HOME to a signed-in profile, this uses its allowance")
	}
	p, err := open(ctx, Options{Profile: provider.Profile{AccountID: "test", Home: home}}, "openai")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return managed(p)
}

func report(t *testing.T, what string, res provider.Result, err error, want string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if !strings.Contains(res.Text, want) {
		t.Fatalf("%s: random value missing", what)
	}
	u := res.Usage
	if u == nil || u.InputTokens == nil || u.CachedInputTokens == nil || u.OutputTokens == nil {
		t.Fatalf("%s: missing token measurement", what)
	}
	t.Logf("%s: input=%d cached=%d output=%d", what, *u.InputTokens, *u.CachedInputTokens, *u.OutputTokens)
}

func TestLiveNativeLoop(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
	defer cancel()
	p := liveProvider(t, ctx)
	req := request(rand.Text())
	req.Instructions = "Perform only the requested test. Be concise. Only use lookup when explicitly asked. " + strings.Repeat("Test data. ", 900)
	req.Input = "Call lookup twice, once for red and once for blue, then return both labels separated by a space. Do not guess."
	labels := map[string]string{"red": rand.Text(), "blue": rand.Text()}
	held := make(chan struct{}, 1)
	release := make(chan struct{})
	var calls atomic.Int32
	events := []provider.Item{provider.UserMessage{Text: req.Input}}
	h := provider.Handlers{
		OnEvent: func(_ context.Context, e provider.Event) error { events = append(events, e.Item); return nil },
		OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
			var args struct{ Key string }
			if json.Unmarshal(c.Arguments, &args) != nil || labels[args.Key] == "" {
				return provider.ToolResult{}, errors.New("unexpected lookup")
			}
			if calls.Add(1) == 1 {
				held <- struct{}{}
			}
			select {
			case <-release:
				return provider.ToolResult{Text: labels[args.Key]}, nil
			case <-ctx.Done():
				return provider.ToolResult{}, ctx.Err()
			}
		}}
	type outcome struct {
		r   provider.Result
		err error
	}
	done := make(chan outcome, 1)
	go func() { r, err := p.Run(ctx, req, h); done <- outcome{r, err} }()
	select {
	case <-held:
	case o := <-done:
		t.Fatalf("no tool: %v", o.err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := p.Run(ctx, req, h); !errors.Is(err, provider.ErrSessionBusy) {
		t.Fatal("overlap:", err)
	}
	other := request(rand.Text())
	other.Tools = nil
	token := rand.Text()
	other.Instructions = "Use no tools."
	other.Input = "Print exactly " + token
	res, err := p.Run(ctx, other, provider.Handlers{})
	report(t, "independent thread during pending tool", res, err, token)
	close(release)
	o := <-done
	report(t, "two lookups", o.r, o.err, labels["red"])
	if !strings.Contains(o.r.Text, labels["blue"]) || calls.Load() != 2 {
		t.Fatalf("wrong label or lookup count: %d", calls.Load())
	}
	t.Logf("saved %d visible events", len(events)-1)
	h.OnToolCall = func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
		return provider.ToolResult{}, errors.New("unexpected repeated tool")
	}
	h.OnEvent = nil
	req.Input = "Without tools, give only the label returned for red earlier."
	res, err = p.Run(ctx, req, h)
	report(t, "same thread recall", res, err, labels["red"])
	id := p.profile.lookup(digest([]byte(req.SessionID))).Thread
	p.Close()
	fresh := liveProvider(t, ctx)
	req.Input = "Without invoking tools, give the original red label again."
	res, err = fresh.Run(ctx, req, h)
	report(t, "native resume after restart", res, err, labels["red"])
	if fresh.profile.lookup(digest([]byte(req.SessionID))).Thread != id || calls.Load() != 2 {
		t.Fatal("thread changed or repeated tool")
	}

}

func TestLiveToolInterrupt(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 120*time.Second)
	defer stop()
	p := liveProvider(t, ctx)
	req := request(rand.Text())
	req.Instructions = "Only use lookup when explicitly asked. Be concise."
	label := rand.Text()
	req.Input = "Without using tools, repeat this original label exactly: " + label
	noTools := provider.Handlers{OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
		return provider.ToolResult{}, errors.New("unexpected tool")
	}}
	initial, err := p.Run(ctx, req, noTools)
	report(t, "before interrupt", initial, err, label)
	req.RunID = "interrupt"
	req.Input = "Call lookup once with key red. Report the value you get."
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	var calls atomic.Int32
	h := provider.Handlers{OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
		calls.Add(1)
		cancel()
		<-ctx.Done()
		return provider.ToolResult{}, ctx.Err()
	}}
	if _, err := p.Run(run, req, h); !errors.Is(err, context.Canceled) || calls.Load() != 1 {
		t.Fatalf("tool interrupt: calls=%d, err=%v", calls.Load(), err)
	}
	if _, err := p.Run(ctx, req, h); !errors.Is(err, ErrSessionLost) {
		t.Fatalf("unsafe continuation: %v", err)
	}

	evidence, err := p.InspectRecovery(ctx, req.SessionID)
	if err != nil || evidence.RunID != req.RunID || !evidence.CanRollback {
		t.Fatal("missing rollback point", err)
	}
	if err := p.Rollback(ctx, req.SessionID); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p = liveProvider(t, ctx)
	status, err := p.SessionStatus(ctx, req.SessionID)
	if err != nil || status.State != provider.SessionIdle || status.LastCommitted == nil || status.LastCommitted.RunID != initial.RunID {
		t.Fatal("lost checkpoint", err)
	}
	req.RunID = ""
	req.Input = "Without using any tools, repeat only the original label."
	result, err := p.Run(ctx, req, noTools)
	report(t, "native fork after restart", result, err, label)
}
