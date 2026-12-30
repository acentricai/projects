// Package testkit exercises the same lifecycle contract through each adapter.
package testkit

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

// Lifecycle expects a one-slot provider, a tool-using request and a fixture
// that finishes successfully after all tools have returned.
func Lifecycle(t *testing.T, open func() provider.Provider, r provider.Request) {
	t.Helper()
	for _, mode := range []string{"drain", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			r := r
			r.SessionID += "-" + mode
			p := open()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			entered := make(chan struct{})
			resume := make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			defer release()
			done := make(chan error, 1)
			if _, err := p.Adopt(ctx, r.AccountID, r.SessionID, provider.Adoption{}); !errors.Is(err, provider.ErrSessionNotFound) {
				t.Fatal("adoption", err)
			}
			if err := p.Rollback(ctx, r.AccountID, r.SessionID); !errors.Is(err, provider.ErrSessionNotFound) {
				t.Fatal("rollback", err)
			}
			if _, err := p.InspectRecovery(ctx, r.SessionID); !errors.Is(err, provider.ErrSessionNotFound) {
				t.Fatal("inspection", err)
			}
			if _, err := p.SessionStatus(ctx, r.SessionID); !errors.Is(err, provider.ErrSessionNotFound) {
				t.Fatal(err)
			}
			cancelled, stopRead := context.WithCancel(ctx)
			stopRead()
			if _, err := p.Adopt(cancelled, r.AccountID, r.SessionID, provider.Adoption{}); !errors.Is(err, context.Canceled) {
				t.Fatal("adoption", err)
			}
			if err := p.Rollback(cancelled, r.AccountID, r.SessionID); !errors.Is(err, context.Canceled) {
				t.Fatal("rollback", err)
			}
			if _, err := p.InspectRecovery(cancelled, r.SessionID); !errors.Is(err, context.Canceled) {
				t.Fatal("cancelled inspection", err)
			}
			if _, err := p.Adopt(ctx, r.AccountID, " ", provider.Adoption{}); !errors.Is(err, provider.ErrInvalidRequest) {
				t.Fatal("adoption", err)
			}
			if err := p.Rollback(ctx, r.AccountID, " "); !errors.Is(err, provider.ErrInvalidRequest) {
				t.Fatal("rollback", err)
			}
			if _, err := p.InspectRecovery(ctx, " "); !errors.Is(err, provider.ErrInvalidRequest) {
				t.Fatal("invalid session", err)
			}
			first := sync.OnceFunc(func() { close(entered); <-resume })
			var id string
			h := provider.Handlers{
				OnEvent: func(ctx context.Context, e provider.Event) error {
					s, err := p.SessionStatus(ctx, r.SessionID)
					if err != nil || s.RunID != e.RunID || s.RunID == "" || s.Model != r.Model || s.StartedAt.IsZero() || s.SessionID != r.SessionID {
						t.Errorf("event status %+v, err %v, run %s", s, err, e.RunID)
					}
					if id == "" {
						id = e.RunID
					} else if id != e.RunID {
						t.Error("run ID changed")
					}
					want := provider.SessionWaitingForTools
					if _, ok := e.Item.(provider.AssistantMessage); ok {
						want = provider.SessionRunning
					}
					if s.State != want || p.Stats().PendingToolCalls != s.PendingToolCalls {
						t.Errorf("status %+v, want %s", s, want)
					}
					return nil
				},
				OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
					first() // deliberately ignore cancellation until released
					return provider.ToolResult{Text: c.ID, IsError: c.ID == "t2"}, ctx.Err()
				},
			}
			go func() {
				result, err := p.Run(ctx, r, h)
				if err == nil && (result.RunID != id || result.Text == "" || result.Usage == nil) {
					t.Errorf("incomplete result %+v", result)
				}
				done <- err
			}()
			select {
			case <-entered:
			case err := <-done:
				t.Fatalf("run ended before tool: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if s, err := p.SessionStatus(ctx, r.SessionID); err != nil || s.State != provider.SessionWaitingForTools || s.PendingToolCalls != 1 {
				t.Fatal(s, err)
			}
			want := provider.RuntimeStats{ActiveRuns: 1, PendingToolCalls: 1, MaxConcurrentRuns: 1}
			if got := p.Stats(); got != want {
				t.Fatal(got)
			}
			if _, err := p.Adopt(ctx, r.AccountID, r.SessionID, provider.Adoption{}); !errors.Is(err, provider.ErrSessionBusy) {
				t.Fatal("adoption", err)
			}
			if err := p.Rollback(ctx, r.AccountID, r.SessionID); !errors.Is(err, provider.ErrSessionBusy) {
				t.Fatal("rollback", err)
			}
			if _, err := p.InspectRecovery(ctx, r.SessionID); !errors.Is(err, provider.ErrSessionBusy) {
				t.Fatal("inspection", err)
			}
			if _, err := p.Run(ctx, r, h); !errors.Is(err, provider.ErrSessionBusy) {
				t.Fatal(err)
			}
			other := r
			other.SessionID = "other"
			if _, err := p.InspectRecovery(ctx, other.SessionID); !errors.Is(err, provider.ErrCapacityExceeded) {
				t.Fatal("inspection", err)
			}
			if _, err := p.Run(ctx, other, h); !errors.Is(err, provider.ErrCapacityExceeded) {
				t.Fatal(err)
			}
			if _, err := p.Adopt(ctx, r.AccountID, other.SessionID, provider.Adoption{}); !errors.Is(err, provider.ErrCapacityExceeded) {
				t.Fatal("adoption", err)
			}
			if err := p.Rollback(ctx, r.AccountID, other.SessionID); !errors.Is(err, provider.ErrCapacityExceeded) {
				t.Fatal(err)
			}
			if adapter, ok := p.(provider.RestoreProvider); ok {
				config := other
				config.Input = ""
				if err := adapter.Restore(ctx, config, []provider.Item{provider.UserMessage{Text: "restore"}}); !errors.Is(err, provider.ErrCapacityExceeded) {
					t.Fatal(err)
				}
			}
			if _, err := p.SessionStatus(ctx, other.SessionID); !errors.Is(err, provider.ErrSessionNotFound) {
				t.Fatal(err)
			}
			if mode == "drain" {
				stopped := make(chan error, 1)
				go func() { stopped <- p.Shutdown(ctx) }()
				for !p.Stats().ShuttingDown {
					if ctx.Err() != nil {
						t.Fatal(ctx.Err())
					}
					time.Sleep(time.Millisecond)
				}
				if _, err := p.Run(ctx, other, h); !errors.Is(err, provider.ErrClosed) {
					t.Fatal(err)
				}
				release()
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if err := <-stopped; err != nil {
					t.Fatal(err)
				}
			} else {
				deadline, stop := context.WithTimeout(ctx, 10*time.Millisecond)
				defer stop()
				if err := p.Shutdown(deadline); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal(err)
				}
				want.ShuttingDown = true
				if got := p.Stats(); got != want {
					t.Fatal(got)
				}
				if s, err := p.SessionStatus(ctx, r.SessionID); err != nil || s.State != provider.SessionCancelling {
					t.Fatal(s, err)
				}
				release()
				if err := <-done; !errors.Is(err, context.Canceled) || !errors.Is(err, provider.ErrSessionLost) {
					t.Fatal(err)
				}
			}
			if err := p.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			if err := p.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := p.Adopt(ctx, r.AccountID, r.SessionID, provider.Adoption{}); !errors.Is(err, provider.ErrClosed) {
				t.Fatal("adoption", err)
			}
			if err := p.Rollback(ctx, r.AccountID, r.SessionID); !errors.Is(err, provider.ErrClosed) {
				t.Fatal("rollback", err)
			}
			if _, err := p.InspectRecovery(ctx, r.SessionID); !errors.Is(err, provider.ErrClosed) {
				t.Fatal("inspection", err)
			}
			if _, err := p.SessionStatus(ctx, r.SessionID); !errors.Is(err, provider.ErrClosed) {
				t.Fatal(err)
			}
			if s := p.Stats(); s.ActiveRuns != 0 || s.PendingToolCalls != 0 || !s.ShuttingDown {
				t.Fatal(s)
			}
			reopened := open()
			state := provider.SessionIdle
			if mode == "timeout" {
				state = provider.SessionRecoveryRequired
			}
			if s, err := reopened.SessionStatus(ctx, r.SessionID); err != nil || s.State != state || s.Model != r.Model || s.RunID != "" || !s.StartedAt.IsZero() {
				t.Fatal(s, err)
			}
			if _, err := reopened.Adopt(ctx, "foreign", r.SessionID, provider.Adoption{}); !errors.Is(err, provider.ErrInvalidRequest) {
				t.Fatal("adoption", err)
			}
			if err := reopened.Rollback(ctx, "foreign", r.SessionID); !errors.Is(err, provider.ErrInvalidRequest) {
				t.Fatal("foreign account", err)
			}
			if mode == "drain" {
				if _, err := reopened.Adopt(ctx, r.AccountID, r.SessionID, provider.Adoption{}); !errors.Is(err, provider.ErrNoRecoveryRequired) {
					t.Fatal("adoption", err)
				}
				if err := reopened.Rollback(ctx, r.AccountID, r.SessionID); !errors.Is(err, provider.ErrNoRecoveryRequired) {
					t.Fatal("healthy rollback", err)
				}
			}
			if err := reopened.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
