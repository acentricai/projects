package accounts

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
)

type waitingAuth struct {
	provider.Authenticator
	entered, closed chan struct{}
}

func (a *waitingAuth) StartSignIn(context.Context) (provider.SignIn, error) {
	return provider.SignIn{ID: "private-id", URL: "https://example.invalid/", Flow: provider.SignInCode, ExpiresAt: time.Now().Add(10 * time.Minute)}, nil
}
func (a *waitingAuth) CompleteSignIn(ctx context.Context, handle string, input provider.SignInInput) (provider.Account, error) {
	if handle != "private-id" || input.Code != "input" {
		return provider.Account{}, provider.ErrProtocol
	}
	close(a.entered)
	<-ctx.Done()
	return provider.Account{}, ctx.Err()
}
func (a *waitingAuth) Close() error { close(a.closed); return nil }

func managed(t *testing.T) *Service {
	t.Helper()
	db := storetest.Open(t, events.Schema, Schema)
	s, err := Open(t.Context(), db, events.New(), storetest.Dir(t), t.TempDir())
	check(t, err)
	t.Cleanup(s.Close)
	return s
}

func TestChallengeLifetime(t *testing.T) {
	for _, mode := range []string{"cancel", "shutdown", "expire"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := managed(t)
				a := &waitingAuth{entered: make(chan struct{}), closed: make(chan struct{})}
				s.auth["claude"] = func(p provider.Profile, flow provider.SignInFlow) (provider.Authenticator, error) {
					if p.Home != filepath.Join(s.dir, p.AccountID) || flow != provider.SignInCode {
						t.Error("untrusted profile or flow")
					}
					return a, nil
				}
				get := func() *Login {
					var v *Login
					check(t, s.db.Read(t.Context(), func(tx *store.Tx) error { var err error; v, _, err = s.Login(tx, "client"); return err }))
					return v
				}
				ctx, cancel := context.WithCancel(t.Context())
				check(t, s.StartLogin(ctx, "client", "claude", "", ""))
				cancel()
				synctest.Wait()
				ch := get()
				if ch == nil || ch.Status != "waiting" || ch.ID == "private-id" {
					t.Fatal("wrong login view")
				}
				check(t, s.Submit("client", ch.ID, "input"))
				<-a.entered
				if s.Submit("client", ch.ID, "input") == nil {
					t.Fatal("concurrent completion accepted")
				}
				switch mode {
				case "cancel":
					var wg sync.WaitGroup
					for range 4 {
						wg.Go(func() { s.CancelLogin("client", ch.ID) })
					}
					wg.Wait()
				case "shutdown":
					s.Close()
				case "expire":
					time.Sleep(11 * time.Minute)
					synctest.Wait()
					if v := get(); v == nil || v.Problem != "expired" || v.URL != "" {
						t.Fatal("failed login retains challenge or lacks explanation")
					}
					time.Sleep(11 * time.Minute)
					synctest.Wait()
				}
				select {
				case <-a.closed:
				default:
					t.Fatal("native challenge stayed open")
				}
				if get() != nil {
					t.Fatal("attempt retained")
				}
			})
		})
	}
}

func TestRegistryRecovery(t *testing.T) {
	s := managed(t)
	ctx := t.Context()
	create := func() Account { a, err := s.beginCreation(ctx, "claude", "Claude"); check(t, err); return a }
	empty, uncertain, removed := create(), create(), create()
	for _, a := range []Account{uncertain, removed} {
		check(t, os.WriteFile(filepath.Join(s.home(a.ID), "native"), nil, 0600))
	}
	write(t, s, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE accounts SET lifecycle='removed' WHERE id=?`, removed.ID)
		return err
	})
	s.Close()
	next, err := Open(ctx, s.db, s.log, filepath.Dir(s.dir), "")
	check(t, err)
	defer next.Close()
	for _, a := range []Account{empty, removed} {
		if _, err := os.Stat(s.home(a.ID)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("incomplete operation survived")
		}
	}
	if _, err := next.get(ctx, uncertain.ID); err != nil {
		t.Fatal("lost a possible login", err)
	}
	if _, err := os.Stat(filepath.Join(s.home(uncertain.ID), "native")); err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(s.dir, "backup")
	check(t, os.Mkdir(extra, 0700))
	if err := next.recoverProfiles(ctx); !errors.Is(err, errProfile) {
		t.Fatal("accepted unexpected files", err)
	}
	check(t, os.Remove(extra))
}

func TestProfilePaths(t *testing.T) {
	s := managed(t)
	ctx := t.Context()
	a, err := s.beginCreation(ctx, "claude", "Claude")
	check(t, err)
	check(t, s.finishCreation(ctx, a.ID, true, Observation{State: "unverified"}))
	check(t, os.Remove(s.home(a.ID)))
	check(t, os.Symlink(storetest.Dir(t), s.home(a.ID)))
	if _, err := s.authenticator(a, ""); !errors.Is(err, errProfile) {
		t.Fatal("opened substituted profile", err)
	}
	if err := s.recoverProfiles(ctx); !errors.Is(err, errProfile) {
		t.Fatal("reopened substituted profile", err)
	}
	check(t, os.Remove(s.home(a.ID)))
	check(t, os.Mkdir(s.home(a.ID), 0700))
	check(t, os.Chmod(s.home(a.ID), 0755))
	if err := s.recoverProfiles(ctx); !errors.Is(err, errProfile) {
		t.Fatal("reopened insecure profile", err)
	}
}
