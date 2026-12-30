package github

import (
	"context"
	"errors"
	"net/url"
	"time"

	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// Both sign-in and reconnect use these five permissions. offline_access
// requests renewable credentials without adding a GitHub permission.
const scopes = "repo workflow read:user read:org write:packages offline_access"

var (
	errIdentity = errors.New("GitHub account does not match")
	errDeclined = errors.New("the owner declined the sign-in")
	errExpired  = errors.New("the GitHub code expired")
)

// Login is visible only to the client that started it. It never contains
// the device secret, a provider token or a raw error from GitHub.
type Login struct {
	ID, Account     string
	Status, Problem string
	URL, UserCode   string
	ExpiresAt       time.Time
}

type signIn struct {
	label  string
	view   Login
	cancel context.CancelFunc
	done   chan struct{}
}

type Settings struct {
	Number   int64
	Login    *Login
	Accounts []Account
}

// Settings reads the pending challenge before the accounts. Its disappearance
// after success must always be accompanied by the newly committed account.
func (g *Service) Settings(ctx context.Context, label string) (Settings, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out Settings
	if a := g.latest; a != nil && a.label == label {
		view := a.view
		out.Login = &view
	}
	err := g.db.Read(ctx, func(tx *store.Tx) error {
		var err error
		out.Accounts, err = g.List(tx)
		if err != nil {
			return err
		}
		out.Number, err = g.log.Head(tx)
		return err
	})
	return out, err
}

// Start reserves the only active GitHub sign-in. Getting the challenge and
// polling both use the service lifetime, not the initiating HTTP request's.
func (g *Service) Start(ctx context.Context, label, account string) error {
	if label == "" {
		return problem.Invalid.Errorf("sign-in needs a client label")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.life.Err() != nil {
		return store.ErrClosed
	}
	if account != "" {
		err := g.db.Read(ctx, func(tx *store.Tx) error {
			var exists bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM github WHERE id=?)`, account).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return errUnknown
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if g.latest != nil && g.latest.view.Status != "failed" {
		return problem.Conflict.Errorf("a GitHub sign-in is already in progress")
	}
	life, cancel := context.WithCancel(g.life)
	a := &signIn{
		label: label, cancel: cancel, done: make(chan struct{}),
		view: Login{ID: newID(), Account: account, Status: "starting"},
	}
	g.latest = a
	g.tasks.Go(func() {
		defer close(a.done)
		defer cancel()
		err := g.signIn(life, a)
		g.mu.Lock()
		defer g.mu.Unlock()
		if err == nil || life.Err() != nil {
			g.latest = nil
		} else {
			reason := "sign_in_failed"
			switch {
			case errors.Is(err, errIdentity):
				reason = "wrong_github"
			case errors.Is(err, errDeclined):
				reason = "declined"
			case errors.Is(err, errExpired):
				reason = "expired"
			}
			a.view = Login{ID: a.view.ID, Account: account, Status: "failed", Problem: reason}
		}
		_ = g.db.Write(g.life, g.touch)
	})
	return nil
}

// DropClient cancels only a pending login. Connected accounts have no client label.
func (g *Service) DropClient(ctx context.Context, label string) error {
	return g.Cancel(ctx, label, "")
}

// Cancel is harmless for a different client or a stale challenge. Wait for
// the poller to stop before confirming revocation to Gateway.
func (g *Service) Cancel(ctx context.Context, label, id string) error {
	g.mu.Lock()
	a := g.latest
	if a == nil || a.label != label || id != "" && a.view.ID != id {
		g.mu.Unlock()
		return nil
	}
	a.cancel()
	g.mu.Unlock()
	select {
	case <-a.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.latest == a {
		g.latest = nil
		_ = g.db.Write(g.life, g.touch)
	}
	return nil
}

func (g *Service) signIn(ctx context.Context, a *signIn) error {
	var device struct {
		Code            string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		ExpiresIn       int64  `json:"expires_in"`
		Interval        int64  `json:"interval"`
	}
	if err := g.post(ctx, "/login/device/code", url.Values{"scope": {scopes}}, &device); err != nil {
		return err
	}
	if device.Code == "" || device.UserCode == "" || device.VerificationURI != "https://github.com/login/device" ||
		device.ExpiresIn <= 0 || device.ExpiresIn > 3600 {
		return errors.New("invalid GitHub device challenge")
	}
	life, cancel := context.WithTimeout(ctx, time.Duration(device.ExpiresIn)*time.Second)
	defer cancel()
	g.mu.Lock()
	a.view.Status = "waiting"
	a.view.URL = device.VerificationURI
	a.view.UserCode = device.UserCode
	a.view.ExpiresAt, _ = life.Deadline()
	_ = g.db.Write(life, g.touch)
	g.mu.Unlock()

	interval := min(max(device.Interval, 1), 3600)
	for {
		select {
		case <-life.Done():
			return errExpired
		case <-time.After(time.Duration(interval) * time.Second):
		}
		var given grant
		err := g.post(life, "/login/oauth/access_token", url.Values{
			"device_code": {device.Code}, "grant_type": {"urn:ietf:params:oauth:grant-type:device_code"},
		}, &given)
		refused := new(refusal)
		switch {
		case err == nil && given.AccessToken != "":
			// The code is used up now, so don't stop halfway.
			_, err := g.save(context.WithoutCancel(life), given, a.view.Account)
			return err
		case !errors.As(err, &refused):
		// GitHub is out of reach or has a problem, which may pass.
		case refused.Code == "authorization_pending":
		case refused.Code == "slow_down":
			interval += 5
		case refused.Code == "access_denied":
			return errDeclined
		case refused.Code == "expired_token":
			return errExpired
		default:
			return refused
		}
	}
}
