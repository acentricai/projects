//go:build e2e

package codex

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

func currentServer(p *Provider) *server {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.srv
}

func waitStopped(t *testing.T, s *server) {
	t.Helper()
	select {
	case <-s.stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("server still running")
	}
}

func TestIdleRestart(t *testing.T) {
	ctx := t.Context()
	var n atomic.Int32
	var key string
	var mu sync.Mutex
	p := fixtureWithOptions(t, Options{Profile: provider.Profile{Home: t.TempDir()}, IdleTimeout: 150 * time.Millisecond}, func(w http.ResponseWriter, r *http.Request, in inference) {
		checkLookupOnly(t, in)
		mu.Lock()
		defer mu.Unlock()
		if n.Add(1) == 1 {
			key = in.Key
			emit(w, 100, message("old reply"))
			return
		}
		if in.Key == "" || in.Key != key {
			t.Error("cache identity changed")
		}
		seen := false
		for _, item := range in.Input {
			for _, block := range item.Content {
				if block.Text == "old reply" {
					seen = true
				}
			}
		}
		if !seen {
			t.Error("lost history")
		}
		emit(w, 120, message("new reply"))
	})
	req := request("idle")
	h := provider.Handlers{OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
		return provider.ToolResult{}, errors.New("unexpected tool")
	}}
	if _, err := p.Run(ctx, req, h); err != nil {
		t.Fatal(err)
	}
	old := currentServer(p)
	if old == nil || p.Stats().IdleSessions != 1 {
		t.Fatal(p.Stats())
	}
	waitStopped(t, old)
	if currentServer(p) != nil || p.Stats().IdleSessions != 0 {
		t.Fatal("evicted process retained")
	}
	if _, err := acquire(p.profile.home, "test", "fixture"); !errors.Is(err, ErrProfileBusy) {
		t.Fatal("unlocked idle profile", err)
	}
	if s, err := p.SessionStatus(ctx, req.SessionID); err != nil || s.State != provider.SessionIdle || currentServer(p) != nil {
		t.Fatal(s, err)
	}
	req.Input = "followup"
	res, err := p.Run(ctx, req, h)
	if err != nil || res.Text != "new reply" || n.Load() != 2 {
		t.Fatal(res, err)
	}
	checkUsage(t, res.Usage, 120, 60, 5)
	if currentServer(p) == old {
		t.Fatal("did not replace server")
	}
}

func TestIdleLimitDuringToolWait(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	var first atomic.Bool
	p := fixtureWithOptions(t, Options{Profile: provider.Profile{Home: t.TempDir()}, IdleTimeout: 200 * time.Millisecond, MaxIdleThreads: 1}, func(w http.ResponseWriter, r *http.Request, in inference) {
		if first.CompareAndSwap(false, true) {
			emit(w, 110, call("wait"))
			return
		}
		emit(w, 120, message("ok"))
	})
	entered := make(chan struct{})
	release := make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	defer finish()
	h := provider.Handlers{OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
		close(entered)
		select {
		case <-ctx.Done():
			return provider.ToolResult{}, ctx.Err()
		case <-release:
			return provider.ToolResult{Text: "done"}, nil
		}
	}}
	done := make(chan error, 1)
	go func() { _, err := p.Run(ctx, request("busy"), h); done <- err }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	old := currentServer(p)
	for _, id := range []string{"a", "b", "b", "c"} {
		r := request(id)
		r.Tools = nil
		if _, err := p.Run(ctx, r, provider.Handlers{}); err != nil {
			t.Fatal(err)
		}
		if stats := p.Stats(); stats.IdleSessions > 1 || stats.PendingToolCalls != 1 {
			t.Fatal(stats)
		}
	}
	select {
	case <-old.done:
		t.Fatal("active worker evicted")
	case <-time.After(250 * time.Millisecond):
	}
	finish()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	waitStopped(t, old)
	if currentServer(p) != nil || p.Stats().IdleSessions != 0 {
		t.Fatal("overflow not reclaimed")
	}
	for _, id := range []string{"busy", "a", "b", "c"} {
		if s, err := p.SessionStatus(ctx, id); err != nil || s.State != provider.SessionIdle {
			t.Fatal(s, err)
		}
	}
}

func TestWorkerReplacement(t *testing.T) {
	var calls atomic.Int32
	p := fixture(t, func(w http.ResponseWriter, r *http.Request, in inference) {
		calls.Add(1)
		if in.Input[len(in.Input)-1].Content[0].Text == "hold" {
			emit(w, 100, call("wait"))
			return
		}
		emit(w, 100, message("ok"))
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	req := request("interrupted")
	req.Input = "hold"
	entered := make(chan struct{})
	hold := make(chan struct{})
	resume := sync.OnceFunc(func() { close(hold) })
	defer resume()
	h := provider.Handlers{OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
		close(entered)
		<-ctx.Done()
		<-hold
		return provider.ToolResult{}, ctx.Err()
	}}
	done := make(chan error, 1)
	go func() { _, err := p.Run(ctx, req, h); done <- err }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	old := currentServer(p)
	if err := old.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	waitStopped(t, old)
	const siblings = 6
	var wg sync.WaitGroup
	for i := range siblings {
		wg.Go(func() {
			r := request(fmt.Sprint(i))
			r.Tools = nil
			if res, err := p.Run(ctx, r, provider.Handlers{}); err != nil || res.Text != "ok" {
				t.Error(err, res)
			}
		})
	}
	wg.Wait()
	fresh := currentServer(p)
	if fresh == nil || old == fresh || p.Stats().IdleSessions != siblings {
		t.Fatal(p.Stats())
	}
	resume()
	if err := <-done; !errors.Is(err, provider.ErrWorkerLost) || !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal(err)
	}
	if _, err := p.Run(ctx, req, h); !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal(err)
	}
	if currentServer(p) != fresh || calls.Load() != siblings+1 {
		t.Fatal("unexpected restart or retry")
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	waitStopped(t, fresh)
}

func TestRestartChecksProfile(t *testing.T) {
	p := fixture(t, func(http.ResponseWriter, *http.Request, inference) { t.Error("unexpected inference") })
	s := currentServer(p)
	s.close()
	if err := os.Remove(p.profile.catalog); err != nil {
		t.Fatal(err)
	}
	req := request("drift")
	req.Tools = nil
	if _, err := p.Run(t.Context(), req, provider.Handlers{}); !errors.Is(err, ErrIsolation) {
		t.Fatal(err)
	}
	if currentServer(p) != nil || p.Stats().ActiveRuns != 0 {
		t.Fatal("leaked worker or reservation")
	}
}

func TestFailedTurnsCountTowardWorkerBudget(t *testing.T) {
	p := fixtureWithOptions(t, Options{Profile: provider.Profile{Home: t.TempDir()}, MaxIdleThreads: 1}, func(w http.ResponseWriter, r *http.Request, in inference) { emit(w, 100, message("done")) })
	first := currentServer(p)
	refused := errors.New("rejected")
	for _, id := range []string{"a", "b"} {
		r := request(id)
		r.Tools = nil
		if _, err := p.Run(t.Context(), r, provider.Handlers{OnEvent: func(context.Context, provider.Event) error { return refused }}); !errors.Is(err, refused) || !errors.Is(err, provider.ErrSessionLost) {
			t.Fatal(err)
		}
		if p.Stats().IdleSessions != 0 {
			t.Fatal("failed thread cached")
		}
	}
	waitStopped(t, first)
	if currentServer(p) != nil {
		t.Fatal("failed threads retained")
	}
}

func TestRestoreSurvivesWorkerEviction(t *testing.T) {
	p := fixtureWithOptions(t, Options{Profile: provider.Profile{Home: t.TempDir()}, IdleTimeout: 100 * time.Millisecond}, func(w http.ResponseWriter, r *http.Request, in inference) {
		var found bool
		for _, item := range in.Input {
			for _, block := range item.Content {
				if block.Text == "settled" {
					found = true
				}
			}
		}
		if !found {
			t.Error("lost restored history")
		}
		emit(w, 100, message("ok"))
	})
	r := request("restore")
	r.Input = ""
	r.Tools = nil
	if err := p.Restore(t.Context(), r, []provider.Item{provider.UserMessage{Text: "old"}, provider.AssistantMessage{Text: "settled"}}); err != nil {
		t.Fatal(err)
	}
	waitStopped(t, currentServer(p))
	r.Input = "followup"
	if _, err := p.Run(t.Context(), r, provider.Handlers{}); err != nil {
		t.Fatal(err)
	}
}
