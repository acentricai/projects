package antigravity

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
)

func TestSelectorCatalog(t *testing.T) {
	var s setup
	if err := json.Unmarshal([]byte(`{"configOptions":[
 {"id":"model","type":"select","currentValue":"active","options":[{"options":[{"value":"active"},{"value":"slow"},{"value":"slow-high"},{"value":"empty"}]}]},
 {"id":"thought_level","type":"select","currentValue":"high","options":[{"value":"high"}]},
 {"id":"switch","category":"speed","type":"boolean","currentValue":false,"defaultValue":true}
 ]}`), &s); err != nil {
		t.Fatal(err)
	}
	ms, err := s.models([]byte("slow-medium\tMedium\nslow-high\tHigh\nactive-xhigh\tXHigh\nextra\tHidden"))
	if err != nil || len(ms) != 4 {
		t.Fatalf("catalog: %v %v", err, ms)
	}
	a, b := ms[0].Capabilities, ms[1].Capabilities
	if !slices.Equal(a.Reasoning.Levels, []provider.Reasoning{"high"}) || a.Reasoning.Default != "" {
		t.Fatalf("active: %+v", a)
	}
	if !slices.Equal(b.Reasoning.Levels, []provider.Reasoning{"medium"}) || ms[3].Capabilities.Reasoning.Levels != nil {
		t.Fatal("capability leaked across choices")
	}
}

func TestProfileLogin(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	bin := filepath.Join(home, "agy")
	script := `#!/bin/sh
set -eu
test "$AGY_CLI_FORCE_FILE_TOKEN_STORAGE" = 1
case "$*" in
 --version) echo ` + provider.AntigravityVersion + ` ;;
 'login --status')
  if [ -f "$HOME/down" ]; then echo 'Error: could not verify saved credentials: oauth2: "temporarily_unavailable"' >&2; exit 1; fi
  test -f "$HOME/login" ;;
 'login --no-browser')
 echo 'https://accounts.google.com/o/oauth2/auth?test=1'
 read -r code
 test "$code" = accepted
 touch "$HOME/login" ;;
 logout)
 if [ -f "$HOME/fail" ]; then exit 2; fi
 rm "$HOME/login" ;;
 *) exit 2 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	o := Options{Profile: provider.Profile{Home: home, AccountID: "local"}, BinaryPath: bin}
	a, err := NewAuthenticator(o)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	c, err := a.StartSignIn(ctx)
	if err != nil || c.Flow != provider.SignInCode {
		t.Fatal(err)
	}
	if _, err = New(ctx, o); !errors.Is(err, provider.ErrProfileBusy) {
		t.Fatal("unlocked during login")
	}
	if _, err = a.CompleteSignIn(ctx, c.ID, provider.SignInInput{Code: "two\nlines"}); !errors.Is(err, provider.ErrSignInInput) {
		t.Fatal(err)
	}
	account, err := a.CompleteSignIn(ctx, c.ID, provider.SignInInput{Code: "accepted"})
	if err != nil || account.ID != "local" {
		t.Fatal("completion failed", err)
	}
	if _, err = a.StartSignIn(ctx); !errors.Is(err, provider.ErrAlreadySignedIn) {
		t.Fatal(err)
	}
	// The login server is down. Nothing may take that for a sign-out.
	down := filepath.Join(home, "down")
	if err = os.WriteFile(down, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = a.Status(ctx); !errors.Is(err, provider.ErrLoginServer) || errors.Is(err, provider.ErrLogin) {
		t.Fatal(err)
	}
	if err = os.Remove(down); err != nil {
		t.Fatal(err)
	}
	different := o
	different.AccountID = "other"
	if _, err := New(ctx, different); !errors.Is(err, provider.ErrLogin) {
		t.Fatal("wrong owner", err)
	}
	p, err := open(ctx, o, provider.AntigravityVersion)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.CreateSession(ctx, provider.SessionConfig{ID: "old", Model: "active"}); err != nil {
		t.Fatal(err)
	}
	if err = a.SignOut(ctx); !errors.Is(err, provider.ErrProfileBusy) {
		t.Fatalf("logout while open: %v", err)
	}
	p.Close()
	// Even a failed logout may have changed credentials. Seal first and allow
	// only the logout to be retried, never an old session under a new login.
	fail := filepath.Join(home, "fail")
	if err = os.WriteFile(fail, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err = a.SignOut(ctx); !errors.Is(err, provider.ErrAuth) {
		t.Fatal("expected failed logout", err)
	}
	if _, err = New(ctx, o); !errors.Is(err, provider.ErrLogin) {
		t.Fatal("failed logout unsealed profile", err)
	}
	if err = os.Remove(fail); err != nil {
		t.Fatal(err)
	}
	if err = a.SignOut(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = a.Status(ctx); !errors.Is(err, provider.ErrNotSignedIn) {
		t.Fatal(err)
	}
	if saved, err := p.hasSessions(); err != nil || !saved {
		t.Fatal("lost session")
	}
	if _, err = a.StartSignIn(ctx); !errors.Is(err, provider.ErrLogin) {
		t.Fatal("unverifiable re-login allowed")
	}
	if _, err = New(ctx, o); !errors.Is(err, provider.ErrLogin) {
		t.Fatal("disconnected session reopened")
	}
}
