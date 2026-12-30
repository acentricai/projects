package lifecycle

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/acentricai/projects/core/internal/provider"
)

func TestCoalescedReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := New(provider.RuntimeOptions{MaxConcurrentRuns: 1}, func() error { return nil })
		ctx := t.Context()
		_, release, err := m.Begin(ctx, provider.Request{SessionID: "busy"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		gate := make(chan struct{})
		calls := 0
		fn := func(ctx context.Context) (provider.Catalog, error) {
			calls++
			select {
			case <-gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return provider.Catalog{{ID: "a", Capabilities: provider.ModelCapabilities{Persistent: provider.PersistentCapabilities{Supported: new(true)}, Speed: provider.SpeedCapabilities{Modes: []provider.Speed{"fast"}, Descriptions: map[provider.Speed]string{"fast": "test"}}}}}, nil
		}
		first, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { _, e := Models(first, m, fn); done <- e }()
		synctest.Wait()
		results := make(chan provider.Catalog, 2)
		for range 2 {
			go func() {
				v, e := Models(ctx, m, fn)
				if e != nil {
					t.Error(e)
				}
				results <- v
			}()
		}
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		close(gate)
		a, b := <-results, <-results
		if calls != 1 || len(a) != 1 || len(b) != 1 {
			t.Fatal("read not shared")
		}
		a[0].Capabilities.Speed.Modes[0] = "other"
		a[0].Capabilities.Speed.Descriptions["fast"] = "other"
		*a[0].Capabilities.Persistent.Supported = false
		c := b[0].Capabilities
		if c.Speed.Modes[0] != "fast" || c.Speed.Descriptions["fast"] != "test" || !*c.Persistent.Supported {
			t.Fatal("shared mutable result")
		}
		release()
		go func() {
			_, err := Account(ctx, m, func(ctx context.Context) (provider.Account, error) {
				<-ctx.Done()
				return provider.Account{}, ctx.Err()
			})
			done <- err
		}()
		synctest.Wait()
		if err = m.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if _, err := Models(ctx, m, fn); !errors.Is(err, provider.ErrClosed) {
			t.Fatal(err)
		}
	})
}

func TestLimitSnapshotOwnershipAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := New(provider.RuntimeOptions{}, func() error { return nil })
		ctx := t.Context()
		source := provider.Limits{OrdinaryUsageAllowed: new(false), ExtraUsageEnabled: new(true),
			Windows: []provider.LimitWindow{{ModelPrefixes: []string{"gemini-"}}},
			Pools:   []provider.LimitPool{{SpendControlReached: new(false), Credits: &provider.CreditBalance{Balance: "3"}, IndividualLimit: &provider.SpendLimit{RemainingPercent: new(75.0)}}}}
		a, err := Limits(ctx, m, func(context.Context) (provider.Limits, error) { return source, nil })
		if err != nil {
			t.Fatal(err)
		}
		a.Windows[0].ModelPrefixes[0] = "x"
		*a.OrdinaryUsageAllowed = true
		*a.ExtraUsageEnabled = false
		*a.Pools[0].SpendControlReached = true
		a.Pools[0].Credits.Balance = "0"
		*a.Pools[0].IndividualLimit.RemainingPercent = 0
		pool := source.Pools[0]
		if source.Windows[0].ModelPrefixes[0] != "gemini-" || *source.OrdinaryUsageAllowed || !*source.ExtraUsageEnabled || *pool.SpendControlReached || pool.Credits.Balance != "3" || *pool.IndividualLimit.RemainingPercent != 75 {
			t.Fatal("shared mutable quota report")
		}
		waiting, cancel := context.WithCancel(ctx)
		result := make(chan error, 1)
		stopped := make(chan struct{})
		go func() {
			_, err := Limits(waiting, m, func(ctx context.Context) (provider.Limits, error) {
				defer close(stopped)
				<-ctx.Done()
				return provider.Limits{}, ctx.Err()
			})
			result <- err
		}()
		synctest.Wait()
		cancel()
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		<-stopped
		if err = m.Close(); err != nil {
			t.Fatal(err)
		}
	})
}
