package accounts

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/acentricai/projects/core/internal/provider"
)

type testProvider struct {
	provider.Provider
	info   provider.Account
	failed error
	closes atomic.Int32
}

func (p *testProvider) Account(context.Context) (provider.Account, error) { return p.info, p.failed }
func (p *testProvider) Close() error                                      { p.closes.Add(1); return nil }

func nothing(context.Context, provider.Provider) error { return nil }

func TestProviderSharing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, other := &testProvider{}, &testProvider{}
		var starts atomic.Int32
		open := make(chan struct{})
		s, id := newAccounts(t, func(ctx context.Context, p provider.Profile) (provider.Provider, error) {
			if p.AccountID == other.info.ID {
				return other, nil
			}
			starts.Add(1)
			select {
			case <-open:
				return first, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		second := register(t, s, "test")
		first.info = provider.Account{ID: string(id), Provider: "test"}
		other.info = provider.Account{ID: string(second), Provider: "test"}
		ctx := t.Context()
		// The one who started it may leave. The others still get the same runtime.
		leader, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- s.with(leader, id, nothing) }()
		synctest.Wait()
		const n = 12
		release := make(chan struct{})
		var entered atomic.Int32
		var wg sync.WaitGroup
		for range n {
			wg.Go(func() {
				err := s.with(ctx, id, func(ctx context.Context, p provider.Provider) error {
					if p != first {
						t.Error("wrong provider")
					}
					entered.Add(1)
					<-release
					return ctx.Err()
				})
				if err != nil {
					t.Error(err)
				}
			})
		}
		synctest.Wait()
		cancel()
		if !errors.Is(<-done, context.Canceled) {
			t.Fatal("the first one did not leave")
		}
		check(t, s.with(ctx, second, func(_ context.Context, p provider.Provider) error {
			if p != other {
				t.Error("one runtime for two accounts")
			}
			return nil
		}))
		if err := s.Unload(id); !errors.Is(err, ErrBusy) {
			t.Fatal("unloaded while opening", err)
		}
		close(open)
		synctest.Wait()
		if starts.Load() != 1 || entered.Load() != n {
			t.Fatal("startup was repeated or borrowers waited for each other")
		}
		if err := s.Unload(id); !errors.Is(err, ErrBusy) {
			t.Fatal("unloaded during use", err)
		}
		close(release)
		wg.Wait()
		if err := s.with(ctx, id, nothing); err != nil || starts.Load() != 1 {
			t.Fatal("idle runtime not reused", err)
		}
		for range 2 {
			if err := s.Unload(id); err != nil || first.closes.Load() != 1 || other.closes.Load() != 0 {
				t.Fatal("incorrect release", err)
			}
		}
		s.Close()
		if other.closes.Load() != 1 {
			t.Fatal("an idle runtime stayed open")
		}
	})
}

func TestProviderFailure(t *testing.T) {
	first, next := &testProvider{}, &testProvider{}
	var starts atomic.Int32
	s, id := newAccounts(t, func(context.Context, provider.Profile) (provider.Provider, error) {
		switch starts.Add(1) {
		case 1:
			return nil, provider.ErrProfileBusy
		case 2:
			return first, nil
		}
		return next, nil
	})
	first.info = provider.Account{ID: string(id), Provider: "test"}
	next.info = first.info
	ctx := t.Context()
	if err := s.with(ctx, id, nothing); !errors.Is(err, provider.ErrProfileBusy) {
		t.Fatal(err)
	}
	err := s.with(ctx, id, func(ctx context.Context, p provider.Provider) error {
		if p != first {
			t.Fatal("the failed startup was kept")
		}
		lost := errors.Join(provider.ErrSessionLost, provider.ErrRuntimeLost)
		attempts := 0
		if err := s.with(ctx, id, func(context.Context, provider.Provider) error { attempts++; return lost }); err != lost || attempts != 1 {
			t.Fatal("repeated work or changed the error", err)
		}
		if err := s.with(ctx, id, nothing); !errors.Is(err, ErrBusy) || first.closes.Load() != 0 {
			t.Fatal("a failed runtime took new work or closed under a borrower", err)
		}
		return nil
	})
	if err != nil || first.closes.Load() != 1 {
		t.Fatal("a failed runtime must close once", err)
	}
	if err := s.with(ctx, id, func(context.Context, provider.Provider) error { return provider.ErrSessionLost }); !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal(err)
	}
	if err := s.with(ctx, id, nothing); err != nil || starts.Load() != 3 || next.closes.Load() != 0 {
		t.Fatal("one interrupted session retired the runtime", err)
	}
	// The login is checked again when a runtime starts.
	check(t, s.Unload(id))
	for _, wrong := range []struct {
		info provider.Account
		err  error
	}{{next.info, provider.ErrNotSignedIn}, {provider.Account{ID: "other", Provider: "test"}, nil}} {
		closes := next.closes.Load()
		next.info, next.failed = wrong.info, wrong.err
		if err := s.with(ctx, id, nothing); !errors.Is(err, provider.ErrLogin) || next.closes.Load() != closes+1 {
			t.Fatal("used a runtime with a wrong login", err)
		}
	}
}

func TestProviderShutdown(t *testing.T) {
	for _, mode := range []string{"last waiter", "opening", "running"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := &testProvider{}
				s, id := newAccounts(t, func(ctx context.Context, _ provider.Profile) (provider.Provider, error) {
					if mode == "running" {
						return p, nil
					}
					<-ctx.Done()
					return nil, ctx.Err()
				})
				p.info = provider.Account{ID: string(id), Provider: "test"}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() {
					done <- s.with(ctx, id, func(ctx context.Context, _ provider.Provider) error {
						<-ctx.Done()
						if p.closes.Load() != 0 {
							t.Error("closed under a borrower")
						}
						return ctx.Err()
					})
				}()
				synctest.Wait()
				if mode == "last waiter" {
					cancel()
					synctest.Wait()
					if err := s.Unload(id); err != nil {
						t.Fatal("an abandoned startup still holds the profile")
					}
				}
				var wg sync.WaitGroup
				for range 3 {
					wg.Go(func() {
						s.Close()
						if mode == "running" && p.closes.Load() != 1 {
							t.Error("Close returned early")
						}
					})
				}
				wg.Wait()
				if err := <-done; !errors.Is(err, context.Canceled) && !errors.Is(err, provider.ErrClosed) {
					t.Fatal(err)
				}
				if err := s.with(t.Context(), id, nothing); !errors.Is(err, provider.ErrClosed) {
					t.Fatal("lent after Close", err)
				}
			})
		})
	}
}
