package adaptertest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
)

// Stress exercises a three-slot provider with independent blocked callbacks.
// The first tool in each turn waits, so reaching capacity is deterministic.
func Stress(t *testing.T, p Provider, base adapter.Request) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	for round := range 3 {
		gate := make(chan struct{})
		start := func(i int) (adapter.Request, context.CancelFunc, <-chan error) {
			req := base
			req.SessionID = fmt.Sprintf("stress-%d-%d", round, i)
			req.RunID = "run-" + req.SessionID
			child, stop := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() {
				res, err := p.Run(child, req, provider.Handlers{
					OnEvent: func(ctx context.Context, e provider.Event) error {
						if e.RunID != req.RunID {
							return errors.New("misrouted event")
						}
						return nil
					},
					OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
						select {
						case <-ctx.Done():
							return provider.ToolResult{}, ctx.Err()
						case <-gate:
							return provider.ToolResult{Text: c.ID, IsError: c.ID == "t2"}, nil
						}
					},
				})
				if err == nil && (res.RunID != req.RunID || res.Text == "" || res.Usage == nil) {
					err = fmt.Errorf("invalid result %+v", res)
				}
				done <- err
			}()
			return req, stop, done
		}
		var req [4]adapter.Request
		var stop [4]context.CancelFunc
		var done [4]<-chan error
		waitForTools := func(indices ...int) {
			t.Helper()
			for {
				ready := true
				for _, i := range indices {
					select {
					case err := <-done[i]:
						t.Fatalf("turn %d ended before release: %v", i, err)
					default:
					}
					status, err := p.SessionStatus(ctx, req[i].SessionID)
					if err != nil && !errors.Is(err, provider.ErrSessionNotFound) {
						t.Fatal(err)
					}
					if status.State != provider.SessionWaitingForTools || status.RunID != req[i].RunID {
						ready = false
					}
				}
				if ready {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-time.After(5 * time.Millisecond):
				}
			}
			if s := p.Stats(); s.ActiveRuns != 3 || s.PendingToolCalls != 3 {
				t.Fatal(s)
			}
		}
		for i := range 3 {
			req[i], stop[i], done[i] = start(i)
		}
		waitForTools(0, 1, 2)
		var wg sync.WaitGroup
		for i := range 48 {
			wg.Go(func() {
				r := req[i%3]
				want := provider.ErrSessionBusy
				if i%2 == 0 {
					r.SessionID = fmt.Sprintf("overflow-%d", i)
					want = provider.ErrCapacityExceeded
				}
				r.Tools = nil
				if _, err := p.Run(ctx, r, provider.Handlers{}); !errors.Is(err, want) {
					t.Errorf("admission %v, want %v", err, want)
				}
			})
		}
		wg.Wait()
		stop[1]()
		if err := <-done[1]; !errors.Is(err, context.Canceled) || !errors.Is(err, provider.ErrSessionLost) {
			t.Fatal(err)
		}
		if s, err := p.SessionStatus(ctx, req[1].SessionID); err != nil || s.State != provider.SessionRecoveryRequired {
			t.Fatal(s, err)
		}
		req[3], stop[3], done[3] = start(3)
		waitForTools(0, 2, 3)
		close(gate)
		for _, i := range []int{0, 2, 3} {
			if err := <-done[i]; err != nil {
				t.Fatal(err)
			}
			stop[i]()
			if s, err := p.SessionStatus(ctx, req[i].SessionID); err != nil || s.State != provider.SessionIdle {
				t.Fatal(s, err)
			}
		}
		if s := p.Stats(); s.ActiveRuns != 0 || s.PendingToolCalls != 0 {
			t.Fatal(s)
		}
	}
	if err := p.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if s := p.Stats(); s.ActiveRuns != 0 || s.PendingToolCalls != 0 || s.IdleSessions != 0 || !s.ShuttingDown {
		t.Fatal(s)
	}
}
