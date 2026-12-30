package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
)

// What a person types in the test. Everything else is refused.
const (
	standInCode = "test-code"
	standInKey  = "boat_test"
)

// openStandIns starts without accounts. Signing in works as usual, but no
// provider is asked, and the script plays the model of every account.
func (s script) openStandIns(ctx context.Context, db *store.DB, log *events.Log, state string) (*accounts.Service, error) {
	providers, sign := map[string]accounts.Factory{}, map[string]accounts.Authenticator{}
	for _, kind := range []string{"claude", "codex", "antigravity"} {
		providers[kind] = func(_ context.Context, p provider.Profile) (provider.Provider, error) {
			if !signedIn(p) {
				return nil, provider.ErrNotSignedIn
			}
			x, err := scripted.OpenDisk(p, s.play)
			if err != nil {
				return nil, err
			}
			return standIn{x, kind}, nil
		}
		sign[kind] = func(p provider.Profile, flow provider.SignInFlow) (provider.Authenticator, error) {
			return standInLogin{p, kind, flow}, nil
		}
	}
	return accounts.OpenWith(ctx, db, log, state, providers, sign)
}

// standIn is the scripted provider under the name of a real one. Its models keep
// their own, because the ones of Claude must have an exact ID.
type standIn struct {
	*scripted.Provider
	kind string
}

func (p standIn) Account(ctx context.Context) (provider.Account, error) {
	a, err := p.Provider.Account(ctx)
	a.Provider = p.kind
	return a, err
}

func (p standIn) Limits(ctx context.Context) (provider.Limits, error) {
	l, err := p.Provider.Limits(ctx)
	l.Provider = p.kind
	return l, err
}

type standInLogin struct {
	profile provider.Profile
	kind    string
	flow    provider.SignInFlow
}

// The login of a profile is an empty file.
func loginFile(p provider.Profile) string { return filepath.Join(p.Home, "login") }

func signedIn(p provider.Profile) bool {
	_, err := os.Stat(loginFile(p))
	return err == nil
}

func (l standInLogin) Status(context.Context) (provider.Account, error) {
	if !signedIn(l.profile) {
		return provider.Account{}, provider.ErrNotSignedIn
	}
	return provider.Account{ID: l.profile.AccountID, Provider: l.kind}, nil
}

func (l standInLogin) StartSignIn(context.Context) (provider.SignIn, error) {
	in := provider.SignIn{ID: "stand-in", Flow: l.flow, URL: "https://example.test/" + l.kind, ExpiresAt: time.Now().Add(10 * time.Minute)}
	if l.flow == provider.SignInDeviceCode {
		in.UserCode = "TEST-CODE"
	}
	return in, nil
}

func (l standInLogin) CompleteSignIn(ctx context.Context, _ string, in provider.SignInInput) (provider.Account, error) {
	if l.flow == provider.SignInCode && in.Code != standInCode {
		return provider.Account{}, provider.ErrSignInInput
	}
	if err := os.WriteFile(loginFile(l.profile), nil, 0600); err != nil {
		return provider.Account{}, err
	}
	return l.Status(ctx)
}

func (standInLogin) CancelSignIn(context.Context, string) error { return nil }
func (l standInLogin) SignOut(context.Context) error            { return os.Remove(loginFile(l.profile)) }
func (standInLogin) Close() error                               { return nil }

// outside answers for GitHub and Boat, so that neither is ever asked. Boat knows
// its owner but has no sandboxes. Other addresses are refused.
type outside struct{}

func (outside) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		defer r.Body.Close()
	}
	w := httptest.NewRecorder()
	w.Header().Set("Content-Type", "application/json")
	answer := func(status int, body string) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
	switch r.URL.Host + r.URL.Path {
	case "github.com/login/device/code":
		answer(200, `{"device_code":"device","user_code":"TEST-ONLY","verification_uri":"https://github.com/login/device","expires_in":900,"interval":1}`)
	case "github.com/login/oauth/access_token":
		answer(200, `{"scope":"repo,workflow,read:user,read:org,write:packages","access_token":"stand-in","refresh_token":"stand-in","expires_in":36000}`)
	case "api.github.com/user":
		answer(200, `{"id":1,"login":"test-user"}`)
	case "boat.dev/api/v1/me":
		if r.Header.Get("Authorization") != "Bearer "+standInKey {
			answer(401, `{"ok":false}`)
		} else {
			answer(200, `{"ok":true,"user":{"login":"test-user"}}`)
		}
	default:
		answer(503, `{"ok":false,"code":"unavailable"}`)
	}
	res := w.Result()
	res.Request = r
	return res, nil
}
