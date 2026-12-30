package accounts

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
)

// Login is visible only to the client that started it. Neither the local ID
// nor a pasted code is used as the provider's challenge handle.
type Login struct {
	ID, Provider                   string
	Account                        id.Account
	Flow                           provider.SignInFlow
	Status, URL, UserCode, Problem string
	ExpiresAt                      time.Time
}

type attempt struct {
	view   Login // guarded by Service.mu
	cancel context.CancelFunc
	done   chan struct{}
	code   chan string
}

func (s *Service) Login(client string) *Login {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.attempts[client]; t != nil {
		view := t.view
		return &view
	}
	return nil
}

func (s *Service) StartLogin(ctx context.Context, client, kind string, k id.Account, flow provider.SignInFlow) error {
	if client == "" {
		return problem.Invalid.Errorf("sign-in requires a client label")
	}
	if s.auth[kind] == nil {
		return errRuntime
	}
	if flow == "" {
		flow = provider.SignInCode
	}
	if flow != provider.SignInCode {
		return problem.Invalid.Errorf("unsupported sign-in flow")
	}
	if k != "" {
		a, err := s.get(ctx, k)
		if err != nil {
			return err
		}
		if a.Provider != kind || s.Observation(k).State != "signed_out" {
			return problem.Invalid.Errorf("only a signed-out account of this provider can reconnect")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return store.ErrClosed
	}
	for label, t := range s.attempts {
		if t.view.Status != "failed" && (client == label || t.view.Provider == kind) {
			return problem.Conflict.Errorf("a sign-in is already in progress")
		}
	}
	life, cancel := context.WithTimeout(s.life, 20*time.Minute)
	t := &attempt{view: Login{ID: rand.Text(), Provider: kind, Account: k, Flow: flow, Status: "starting"}, cancel: cancel, done: make(chan struct{}), code: make(chan string, 1)}
	s.attempts[client] = t
	s.ops.Go(func() {
		defer close(t.done)
		defer cancel()
		err := s.signIn(life, t)
		s.mu.Lock()
		defer s.mu.Unlock()
		if err == nil || errors.Is(life.Err(), context.Canceled) {
			delete(s.attempts, client)
			return
		}
		reason := "sign_in_failed"
		switch {
		case errors.Is(err, provider.ErrSignInExpired), errors.Is(err, context.DeadlineExceeded):
			reason = "expired"
		case errors.Is(err, errRuntime):
			reason = "runtime_unavailable"
		}
		t.view = Login{ID: t.view.ID, Provider: kind, Account: k, Flow: flow, Status: "failed", Problem: reason}
		// The issuing client may have disappeared while its request was being handled.
		time.AfterFunc(10*time.Minute, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.attempts[client] == t {
				delete(s.attempts, client)
			}
		})
	})
	return nil
}

func (s *Service) signIn(ctx context.Context, t *attempt) error {
	k := t.view.Account
	creating := k == ""
	var a Account
	var err error
	if creating {
		a, err = s.beginCreation(ctx, t.view.Provider, "Claude")
	} else {
		if err := s.reserve(k); err != nil {
			return err
		}
		defer s.release(k)
		a, err = s.get(ctx, k)
	}
	if err != nil {
		return err
	}
	info, err := s.challenge(ctx, a, t)
	v := observation(a, info, err)
	if creating {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		keep := v.State == "connected" || !s.signedOut(cleanup, a)
		if e := s.finishCreation(context.Background(), a.ID, keep, v); e != nil {
			return e
		}
	} else if e := s.observe(a.ID, v); e != nil {
		return e
	}
	if v.State != "connected" && err == nil {
		return provider.ErrLogin
	}
	return err
}

func (s *Service) challenge(ctx context.Context, a Account, t *attempt) (provider.Account, error) {
	auth, err := s.authenticator(a, t.view.Flow)
	if err != nil {
		return provider.Account{}, err
	}
	defer auth.Close()
	ch, err := auth.StartSignIn(ctx)
	if err != nil {
		return provider.Account{}, err
	}
	if ch.Flow != t.view.Flow || ch.ID == "" || ch.URL == "" {
		return provider.Account{}, provider.ErrProtocol
	}
	wait, cancel := context.WithDeadline(ctx, ch.ExpiresAt)
	defer cancel()
	s.mu.Lock()
	t.view.URL, t.view.UserCode, t.view.ExpiresAt, t.view.Status = ch.URL, ch.UserCode, ch.ExpiresAt, "waiting"
	s.mu.Unlock()
	for {
		var input provider.SignInInput
		if ch.Flow == provider.SignInCode {
			select {
			case <-wait.Done():
				return provider.Account{}, wait.Err()
			case input.Code = <-t.code:
			}
		}
		info, err := auth.CompleteSignIn(wait, ch.ID, input)
		if ch.Flow != provider.SignInCode || !errors.Is(err, provider.ErrSignInInput) {
			fault.Point("accounts/login/after-complete")
			return info, err
		}
		s.mu.Lock()
		t.view.Status, t.view.Problem = "waiting", "invalid_code"
		s.mu.Unlock()
	}
}

func (s *Service) Submit(client, login, code string) error {
	code = strings.TrimSpace(code)
	if code == "" || len(code) > 4096 || strings.ContainsAny(code, "\r\n\x00") {
		return problem.Invalid.Errorf("enter one authorization code")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.attempts[client]
	if t == nil || t.view.ID != login || t.view.Flow != provider.SignInCode || t.view.Status != "waiting" || !time.Now().Before(t.view.ExpiresAt) {
		return problem.Conflict.Errorf("this sign-in is not waiting for a code")
	}
	t.view.Status, t.view.Problem = "checking", ""
	t.code <- code
	return nil
}

func (s *Service) CancelLogin(client, login string) {
	s.mu.Lock()
	t := s.attempts[client]
	if t == nil || t.view.ID != login {
		s.mu.Unlock()
		return
	}
	t.cancel()
	if t.view.Status == "failed" {
		delete(s.attempts, client)
	}
	s.mu.Unlock()
	<-t.done
}

func (s *Service) DropClient(_ context.Context, client string) error {
	if v := s.Login(client); v != nil {
		s.CancelLogin(client, v.ID)
	}
	return nil
}
