package auth

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

func TestChallengeLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var m Manager
		ctx := t.Context()
		var cleaned atomic.Int32
		begin := func(life context.Context) (Challenge, error) {
			return Challenge{Cleanup: func() { cleaned.Add(1) }, Finish: func(ctx context.Context, input provider.SignInInput) (provider.Account, error) {
				<-ctx.Done()
				return provider.Account{}, ctx.Err()
			}}, nil
		}
		req, cancel := context.WithCancel(ctx)
		c, err := m.Start(req, begin)
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		synctest.Wait()
		if cleaned.Load() != 0 {
			t.Fatal("HTTP request cancellation ended challenge")
		}
		time.Sleep(time.Until(c.ExpiresAt) + time.Second)
		synctest.Wait()
		if cleaned.Load() != 1 {
			t.Fatal("expired challenge retained")
		}
		if _, err = m.Complete(ctx, c.ID, provider.SignInInput{}); !errors.Is(err, provider.ErrSignInExpired) {
			t.Fatal(err)
		}
		c, err = m.Start(ctx, begin)
		if err != nil {
			t.Fatal(err)
		}
		result := make(chan error, 1)
		go func() { _, err := m.Complete(ctx, c.ID, provider.SignInInput{}); result <- err }()
		synctest.Wait()
		if _, err = m.Complete(ctx, c.ID, provider.SignInInput{}); !errors.Is(err, provider.ErrSignInBusy) {
			t.Fatal(err)
		}
		if err = m.Close(); err != nil {
			t.Fatal(err)
		}
		if err = <-result; !errors.Is(err, context.Canceled) || cleaned.Load() != 2 {
			t.Fatal(err)
		}
		if _, err = m.Start(ctx, begin); !errors.Is(err, provider.ErrClosed) {
			t.Fatal(err)
		}
	})
}

func TestDeviceCodeCompletionDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var m Manager
		defer m.Close()
		for _, wait := range []time.Duration{2 * time.Minute, 11 * time.Minute} {
			c, err := m.Start(t.Context(), func(context.Context) (Challenge, error) {
				return Challenge{
					Flow: provider.SignInDeviceCode, UserCode: "TEST-1234",
					Finish: func(ctx context.Context, _ provider.SignInInput) (provider.Account, error) {
						select {
						case <-time.After(wait):
							return provider.Account{ID: "approved"}, nil
						case <-ctx.Done():
							return provider.Account{}, ctx.Err()
						}
					},
				}, nil
			})
			if err != nil || c.UserCode != "TEST-1234" {
				t.Fatal("missing challenge", err)
			}
			a, err := m.Complete(t.Context(), c.ID, provider.SignInInput{})
			if wait < 10*time.Minute {
				if err != nil || a.ID != "approved" {
					t.Fatal("premature timeout", err)
				}
			} else if !errors.Is(err, provider.ErrSignInExpired) {
				t.Fatal("expected expiry", err)
			}
		}
	})
}
