package accounts

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
)

// Observation is private to the owner. Never persist an observed identity.
type Observation struct {
	State                  string
	Email, Plan, Workspace string
	Problem                string
}

func (s *Service) Observation(k id.Account) Observation {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.observed[k]; ok {
		return v
	}
	return Observation{State: "unverified"}
}

// Connected answers setup locally, even before the first check after a restart.
func (s *Service) Connected(tx *store.Tx) (ok bool, err error) {
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM accounts WHERE lifecycle='ready' AND signed_in)`).Scan(&ok)
	return
}

func observation(a Account, info provider.Account, err error) Observation {
	switch {
	case errors.Is(err, provider.ErrNotSignedIn):
		return Observation{State: "signed_out"}
	case err == nil && info.ID == string(a.ID) && info.Provider == a.Provider:
		return Observation{State: "connected", Email: info.Email, Plan: info.Plan, Workspace: info.Workspace}
	case err == nil || errors.Is(err, provider.ErrLogin):
		return Observation{State: "identity_mismatch", Problem: "identity_mismatch"}
	case errors.Is(err, errRuntime):
		return Observation{State: "unverified", Problem: "runtime_unavailable"}
	default:
		return Observation{State: "unverified", Problem: "check_failed"}
	}
}

func (s *Service) observe(k id.Account, v Observation) error {
	return s.db.Write(context.Background(), func(tx *store.Tx) error {
		if s.Observation(k) == v {
			return nil
		}
		return s.publish(tx, k, v)
	})
}

func (s *Service) publish(tx *store.Tx, k id.Account, v Observation) error {
	if v.State != "unverified" {
		if _, err := tx.Exec(`UPDATE accounts SET signed_in=? WHERE id=?`, v.State == "connected", k); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.observed[k] = v
	if v.State == "signed_out" || v.State == "identity_mismatch" {
		delete(s.catalogs, k)
	}
	s.mu.Unlock()
	return s.log.Touch(tx, events.Account, string(k))
}

func profile(a Account) provider.Profile {
	return provider.Profile{AccountID: string(a.ID), Home: a.Home}
}

var errRuntime = problem.Unavailable.Errorf("the provider runtime is unavailable")

func accountError(err error) error {
	if _, ok := problem.Of(err); ok {
		return err
	}
	return errRuntime
}

func (s *Service) authenticator(a Account, flow provider.SignInFlow) (provider.Authenticator, error) {
	if !private(s.dir) || a.Home != s.home(a.ID) || !private(a.Home) {
		return nil, errProfile
	}
	open := s.auth[a.Provider]
	if open == nil {
		return nil, errRuntime
	}
	auth, err := open(profile(a), flow)
	if err != nil {
		return nil, errRuntime
	}
	return auth, nil
}

// Authentication holds the profile exclusively until the native process has
// stopped. Retire an idle runtime outside the lock, not while others borrow it.
func (s *Service) reserve(k id.Account) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return store.ErrClosed
	}
	l := s.live[k]
	if s.exclusive[k] || l != nil && (l.refs != 0 || l.p == nil || l.retiring) {
		s.mu.Unlock()
		return ErrBusy
	}
	s.exclusive[k] = true
	delete(s.catalogs, k)
	s.ops.Add(1)
	delete(s.live, k)
	s.mu.Unlock()
	if l != nil && l.p.Close() != nil {
		s.release(k)
		return errRuntime
	}
	return nil
}

func (s *Service) release(k id.Account) {
	s.mu.Lock()
	delete(s.exclusive, k)
	s.mu.Unlock()
	s.ops.Done()
}

func (s *Service) get(ctx context.Context, k id.Account) (a Account, err error) {
	err = s.db.Read(ctx, func(tx *store.Tx) (err error) { a, err = Get(tx, k); return err })
	return
}

// Inspect reads a live account without taking a running agent's lease away.
func (s *Service) Inspect(ctx context.Context, k id.Account) (Account, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	s.mu.Lock()
	live := s.live[k] != nil || s.dir == ""
	s.mu.Unlock()
	if live {
		a, err := s.get(ctx, k)
		if err != nil {
			return Account{}, err
		}
		var saved error
		read := false
		err = s.with(ctx, k, func(ctx context.Context, p provider.Provider) error {
			read = true
			info, err := p.Account(ctx)
			v := observation(a, info, err)
			saved = s.observe(k, v)
			if v.State == "identity_mismatch" {
				return provider.ErrLogin
			}
			return err
		})
		if !read {
			return Account{}, accountError(err)
		}
		if saved != nil {
			return Account{}, saved
		}
		return a, nil
	}
	if err := s.reserve(k); err != nil {
		return Account{}, err
	}
	defer s.release(k)
	a, err := s.get(ctx, k)
	if err != nil {
		return Account{}, err
	}
	auth, err := s.authenticator(a, "")
	if errors.Is(err, errProfile) {
		return Account{}, err
	}
	var info provider.Account
	if err == nil {
		defer auth.Close()
		info, err = auth.Status(ctx)
	}
	return a, s.observe(k, observation(a, info, err))
}

func (s *Service) SignOut(ctx context.Context, k id.Account) (Account, error) {
	if err := s.reserve(k); err != nil {
		return Account{}, err
	}
	defer s.release(k)
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	a, err := s.get(ctx, k)
	if err != nil {
		return Account{}, err
	}
	auth, err := s.authenticator(a, "")
	if err != nil {
		return Account{}, err
	}
	defer auth.Close()
	err = auth.SignOut(ctx)
	if err == nil {
		err = provider.ErrNotSignedIn
	}
	v := observation(a, provider.Account{}, err)
	if err := s.observe(k, v); err != nil {
		return Account{}, err
	}
	if v.State != "signed_out" {
		return Account{}, problem.Conflict.Errorf("could not sign out this account")
	}
	return a, nil
}

// Only affirmative evidence permits discarding nonempty native state.
func (s *Service) signedOut(ctx context.Context, a Account) bool {
	if !private(s.dir) || !private(a.Home) || a.Home != s.home(a.ID) {
		return false
	}
	files, err := os.ReadDir(a.Home)
	if err != nil {
		return false
	}
	if len(files) == 0 {
		return true
	}
	auth, err := s.authenticator(a, "")
	if err != nil {
		return false
	}
	defer auth.Close()
	_, err = auth.Status(ctx)
	return errors.Is(err, provider.ErrNotSignedIn)
}
