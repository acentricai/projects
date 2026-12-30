package lifecycle

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
)

func TestConcurrentAdmission(t *testing.T) {
	for _, limit := range []int{0, 4} {
		t.Run(strconv.Itoa(limit), func(t *testing.T) {
			m := New(provider.RuntimeOptions{MaxConcurrentRuns: limit}, func() error { return nil })
			defer m.Close()
			const contenders = 64
			var wg sync.WaitGroup
			var refused atomic.Int32
			releases := make(chan func(), contenders)
			for i := range contenders {
				wg.Go(func() {
					req := adapter.Request{SessionID: strconv.Itoa(i)}
					_, end, err := m.Begin(t.Context(), req, nil)
					switch {
					case err == nil:
						releases <- end
					case errors.Is(err, provider.ErrCapacityExceeded):
						refused.Add(1)
					default:
						t.Error(err)
					}
				})
			}
			wg.Wait()
			close(releases)
			want := limit
			if limit == 0 {
				want = contenders
			}
			if len(releases) != want || m.Stats().ActiveRuns != want || int(refused.Load()) != contenders-want {
				t.Error(m.Stats(), refused.Load())
			}
			for end := range releases {
				end()
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			req := adapter.Request{SessionID: "reuse"}
			if _, _, err := m.Begin(ctx, req, nil); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			_, end, err := m.Begin(t.Context(), req, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer end()
			if s, err := m.Status(t.Context(), req.SessionID, nil); err != nil || s.State != provider.SessionRecovering || s.StartedAt.IsZero() || s.RunID != "" {
				t.Fatal(s, err)
			}
		})
	}
}

func TestEscalateGracefulShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failure := errors.New("cleanup failed")
		calls := 0
		m := New(provider.RuntimeOptions{}, func() error { calls++; return failure })
		ctx, end, err := m.Begin(t.Context(), adapter.Request{SessionID: "a"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		errs := make(chan error, 9)
		go func() { errs <- m.Shutdown(t.Context()) }()
		synctest.Wait()
		if ctx.Err() != nil || !m.Stats().ShuttingDown {
			t.Fatal(ctx.Err(), m.Stats())
		}
		for range 8 {
			go func() { errs <- m.Close() }()
		}
		synctest.Wait()
		if ctx.Err() != context.Canceled || calls != 0 || len(errs) != 0 {
			t.Fatal(ctx.Err(), calls, len(errs))
		}
		end()
		for range cap(errs) {
			if err := <-errs; err != failure {
				t.Fatal(err)
			}
		}
		if calls != 1 {
			t.Fatal(calls)
		}
	})
}

func TestStatusDuringCheckpointWrite(t *testing.T) {
	m := New(provider.RuntimeOptions{}, func() error { return nil })
	defer m.Close()
	reads := 0
	s, err := m.Status(t.Context(), "s", func(id string) (provider.SessionStatus, error) {
		reads++
		if reads == 1 {
			// A complete operation overlaps the checkpoint read. The reader
			// opened the old write-ahead marker before its atomic replacement.
			_, end, err := m.Begin(t.Context(), adapter.Request{SessionID: id}, nil)
			if err != nil {
				t.Fatal(err)
			}
			end()
			return (checkpoint.Record{Pending: true}).Status(id, "model"), nil
		}
		return (checkpoint.Record{}).Status(id, "model"), nil
	})
	if err != nil || s.State != provider.SessionIdle || reads != 2 {
		t.Fatal(s, err, reads)
	}
}
