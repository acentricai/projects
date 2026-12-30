package main

import (
	"errors"
	"net/http"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
)

func TestStandIns(t *testing.T) {
	login := standInLogin{provider.Profile{AccountID: "a", Home: t.TempDir()}, "claude", provider.SignInCode}
	if _, err := login.CompleteSignIn(t.Context(), "stand-in", provider.SignInInput{Code: "other"}); !errors.Is(err, provider.ErrSignInInput) {
		t.Fatal(err)
	}
	if _, err := login.Status(t.Context()); !errors.Is(err, provider.ErrNotSignedIn) {
		t.Fatal(err)
	}
	if a, err := login.CompleteSignIn(t.Context(), "stand-in", provider.SignInInput{Code: standInCode}); err != nil || a.ID != "a" || a.Provider != "claude" {
		t.Fatal(a, err)
	}
	for address, want := range map[string]int{"https://api.github.com/user": 200, "https://boat.dev/api/v1/me": 401, "https://example.com/": 503} {
		r, err := http.NewRequestWithContext(t.Context(), "GET", address, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := outside{}.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Error(address, res.Status)
		}
	}
}
