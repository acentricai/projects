package commands

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/linktest"
)

func TestToolDeliveryRaces(t *testing.T) {
	ctx := t.Context()
	host := &linktest.Machine{}
	host.AfterStart = func(_ context.Context, c link.CommandID) error { host.Finish(c, 0, ""); return nil }
	notices := make(chan Notice, 4)
	h := Handlers{Deliver: func(tx *store.Tx, st Status, n Notice) error { tx.AfterCommit(func() { notices <- n }); return nil }}
	f := open(t, host, h)
	q := Spec{Key: "fast", Kind: AgentBash, Machine: f.m, Agent: "a", Script: "true"}
	first, err := f.s.Start(ctx, q, allow)
	check(t, err)
	first, err = f.s.ResolveTool(first.ID, WaitElapsed)
	check(t, err)
	if first.Mode != Inline {
		t.Fatal("quick exit detached")
	}
	check(t, f.s.Forget(ctx, first.ID))
	f.stop()
	f.start(t, h)
	q.Key = "detached"
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			st, err := f.s.Start(ctx, q, allow)
			if err != nil || st.Number != 2 {
				t.Error(err, st.Number)
				return
			}
			st, err = f.s.ResolveTool(st.ID, Immediate)
			if err != nil || st.Mode != Immediate {
				t.Error(err, st.Mode)
			}
		})
	}
	wg.Wait()
	n := receive(t, notices)
	if n.Ref != "b2" || len(notices) != 0 || host.Starts() != 2 {
		t.Fatal("wrong completion count")
	}
	q.Agent = "other"
	if _, err := f.s.Start(ctx, q, allow); !errors.Is(err, problem.Conflict) {
		t.Fatal("changed tool owner", err)
	}
	check(t, f.s.prune(ctx, time.Now().Add(time.Hour)))
	f.stop()
	f.start(t, h)
	q.Key, q.Agent = "third", "a"
	third, err := f.s.Start(ctx, q, allow)
	check(t, err)
	if third.Number != 3 {
		t.Fatal("reused expired reference")
	}
}

// The journal lives in the same transaction now. Failure cannot publish a
// terminal result without recording the corresponding activity transition.
func TestEventObserverRetryAndRestart(t *testing.T) {
	ctx := t.Context()
	host := &linktest.Machine{}
	failed := make(chan struct{})
	var attempts, committed atomic.Int32
	h := Handlers{Activity: func(tx *store.Tx, st Status) error {
		tx.AfterCommit(func() { committed.Add(1) })
		if st.Done() && attempts.Add(1) == 1 {
			close(failed)
			return problem.Busy
		}
		return nil
	}}
	f := open(t, host, h)
	st, err := f.s.Start(ctx, Spec{Key: "tracked", Kind: Automation, Machine: f.m, Agent: "a", Script: "true"}, allow)
	check(t, err)
	host.Finish(st.Command.ID, 0, "")
	receive(t, failed)
	f.stop()
	if committed.Load() != 1 {
		t.Fatal("failed projection committed")
	}
	f.start(t, h)
	f.wait(t, st.ID)
	f.stop()
	if committed.Load() != 2 || host.Starts() != 1 {
		t.Fatal("lost transition or duplicate launch")
	}
}
