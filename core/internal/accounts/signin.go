package accounts

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/events"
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
	DownloadSize, Downloaded       int64
}

type attempt struct {
	view   Login // guarded by Service.mu
	cancel context.CancelFunc
	done   chan struct{}
	code   chan string
}

// Login reads the challenge and change number before reading the account
// list from this snapshot. No transition can fall between them, and a
// successful login cannot disappear without the account being visible.
func (s *Service) Login(tx *store.Tx, client string) (*Login, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	head, err := s.log.Head(tx)
	if t := s.attempts[client]; t != nil {
		view := t.view
		return &view, head, err
	}
	return nil, head, err
}

// The change stream is shared. Never put a client label or login ID on it.
func (s *Service) touchLogin() {
	_ = s.db.Write(s.life, func(tx *store.Tx) error { return s.log.Touch(tx, events.Account, "login") })
}

func (s *Service) StartLogin(ctx context.Context, client, kind string, k id.Account, flow provider.SignInFlow) error {
	if client == "" {
		return problem.Invalid.Errorf("sign-in requires a client label")
	}
	if s.auth[kind] == nil {
		return errRuntime
	}
	if kind == "codex" {
		if flow == "" {
			flow = provider.SignInDeviceCode
		}
		if flow != provider.SignInBrowser && flow != provider.SignInDeviceCode {
			return problem.Invalid.Errorf("Codex requires browser or device code sign-in")
		}
	} else if flow == "" {
		flow = provider.SignInCode
	} else if flow != provider.SignInCode {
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
	t := &attempt{
		view:   Login{ID: rand.Text(), Provider: kind, Account: k, Flow: flow, Status: "starting"},
		cancel: cancel, done: make(chan struct{}), code: make(chan string, 1),
	}
	s.attempts[client] = t
	s.ops.Go(func() {
		defer close(t.done)
		defer cancel()
		s.touchLogin()
		err := s.download(life, t)
		downloadFailed := err != nil
		if err == nil {
			err = s.signIn(life, t)
		}
		defer s.touchLogin()
		s.mu.Lock()
		defer s.mu.Unlock()
		if err == nil || errors.Is(life.Err(), context.Canceled) {
			delete(s.attempts, client)
			return
		}
		reason := "sign_in_failed"
		switch {
		case downloadFailed:
			reason = downloadProblem(err)
		case errors.Is(err, provider.ErrSignInExpired), errors.Is(err, context.DeadlineExceeded):
			reason = "expired"
		case errors.Is(err, errRuntime):
			reason = "runtime_unavailable"
		}
		t.view = Login{ID: t.view.ID, Provider: kind, Account: k, Flow: flow, Status: "failed", Problem: reason}
		// The issuing client may have disappeared while its request was being handled.
		time.AfterFunc(10*time.Minute, func() {
			s.mu.Lock()
			if s.attempts[client] != t {
				s.mu.Unlock()
				return
			}
			delete(s.attempts, client)
			s.mu.Unlock()
			s.touchLogin()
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
		name := map[string]string{"codex": "ChatGPT", "claude": "Claude", "antigravity": "Antigravity"}[t.view.Provider]
		a, err = s.beginCreation(ctx, t.view.Provider, name)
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
	} else {
		// Cancellation can race with the native credential write. A second
		// attempt is safe only when the profile is still signed out.
		if v.State == "unverified" && ctx.Err() != nil {
			cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if s.signedOut(cleanup, a) {
				v = Observation{State: "signed_out"}
			}
		}
		if e := s.observe(a.ID, v); e != nil {
			return e
		}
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
	if ch.Flow != t.view.Flow || ch.ID == "" || ch.URL == "" || ch.Flow == provider.SignInDeviceCode && ch.UserCode == "" {
		return provider.Account{}, provider.ErrProtocol
	}
	wait, cancel := context.WithDeadline(ctx, ch.ExpiresAt)
	defer cancel()
	s.mu.Lock()
	t.view.URL, t.view.UserCode, t.view.ExpiresAt, t.view.Status = ch.URL, ch.UserCode, ch.ExpiresAt, "waiting"
	s.mu.Unlock()
	s.touchLogin()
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
		s.touchLogin()
	}
}

func (s *Service) Submit(client, login, code string) error {
	code = strings.TrimSpace(code)
	if code == "" || len(code) > 4096 || strings.ContainsAny(code, "\r\n\x00") {
		return problem.Invalid.Errorf("enter one authorization code")
	}
	s.mu.Lock()
	t := s.attempts[client]
	if t == nil || t.view.ID != login || t.view.Flow != provider.SignInCode || t.view.Status != "waiting" || !time.Now().Before(t.view.ExpiresAt) {
		s.mu.Unlock()
		return problem.Conflict.Errorf("this sign-in is not waiting for a code")
	}
	t.view.Status, t.view.Problem = "checking", ""
	s.mu.Unlock()
	s.touchLogin()
	t.code <- code
	return nil
}

func (s *Service) CancelLogin(client, login string) { s.cancelLogin(client, login, false) }

func (s *Service) cancelLogin(client, login string, all bool) {
	s.mu.Lock()
	t := s.attempts[client]
	if t == nil || !all && t.view.ID != login {
		s.mu.Unlock()
		return
	}
	t.cancel()
	failed := t.view.Status == "failed"
	if failed {
		delete(s.attempts, client)
	}
	s.mu.Unlock()
	<-t.done
	if failed {
		s.touchLogin()
	}
}

func (s *Service) DropClient(_ context.Context, client string) error {
	s.cancelLogin(client, "", true)
	return nil
}
