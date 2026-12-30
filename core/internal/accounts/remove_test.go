package accounts

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
)

type delayedStatus struct {
	provider.Authenticator
	checking, finish chan struct{}
}

func (a delayedStatus) Status(ctx context.Context) (provider.Account, error) {
	close(a.checking)
	select {
	case <-ctx.Done():
		return provider.Account{}, ctx.Err()
	case <-a.finish:
		return provider.Account{}, provider.ErrNotSignedIn
	}
}
func (a delayedStatus) Close() error { return nil }

func TestRemovalRechecks(t *testing.T) {
	s := managed(t)
	ctx := t.Context()
	a, err := s.beginCreation(ctx, "claude", "Claude")
	check(t, err)
	check(t, s.finishCreation(ctx, a.ID, true, Observation{State: "signed_out"}))
	check(t, os.WriteFile(filepath.Join(s.home(a.ID), "state"), nil, 0600))
	auth := delayedStatus{checking: make(chan struct{}), finish: make(chan struct{})}
	s.auth["claude"] = func(provider.Profile, provider.SignInFlow) (provider.Authenticator, error) { return auth, nil }
	done := make(chan error, 1)
	go func() {
		done <- s.Remove(ctx, a.ID, func(tx *store.Tx, k id.Account) (bool, error) {
			var pending bool
			err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM usage WHERE account=? AND completed_at IS NULL)`, k).Scan(&pending)
			return pending, err
		})
	}()
	<-auth.checking
	if err := s.with(ctx, a.ID, nothing); !errors.Is(err, ErrBusy) {
		t.Error("borrowed during removal", err)
	}
	write(t, s, func(tx *store.Tx) error {
		return BeginUsage(tx, owner, Operation{Choice: Choice{Account: a.ID, Model: "m"}, Session: "one", Run: "run"})
	})
	close(auth.finish)
	if err := <-done; !errors.Is(err, ErrBusy) {
		t.Fatal("removed after a racing write", err)
	}
	if _, err := s.get(ctx, a.ID); err != nil || !private(s.home(a.ID)) {
		t.Fatal("lost profile after refusal", err)
	}
}
