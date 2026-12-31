package codex

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
)

// Codex has to renew its login, and the login server is down or refuses. This compares
// the texts of the real program, because it has no code for the difference.
func TestLoginServer(t *testing.T) {
	needCLI(t)
	codex, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name         string
		code         int // Of the login server. Zero if nothing listens there.
		turn, launch error
		url, script  string
	}{
		{name: "busy", code: 503, turn: provider.ErrLoginServer, launch: provider.ErrLoginServer},
		{name: "down", turn: provider.ErrLoginServer, launch: provider.ErrLoginServer},
		{name: "revoked", code: 400, turn: provider.ErrLogin},
	}
	// Write all scripts before any program starts. A program that starts during a write
	// inherits the open file for a moment, and then the script cannot run ("text file
	// busy").
	for i := range cases {
		c := &cases[i]
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/oauth/token") {
				w.WriteHeader(c.code)
				fmt.Fprint(w, `{"error":"invalid_grant"}`)
				return
			}
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":{"message":"expired","code":"token_expired"}}`)
		}))
		t.Cleanup(api.Close)
		tokens := api.URL + "/oauth/token"
		if c.code == 0 {
			tokens = "http://127.0.0.1:1/oauth/token"
		}
		c.url, c.script = api.URL, filepath.Join(t.TempDir(), "codex")
		body := fmt.Sprintf("#!/bin/sh\nCODEX_REFRESH_TOKEN_URL_OVERRIDE='%s' exec '%s' \"$@\"\n", tokens, codex)
		if err := os.WriteFile(c.script, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			opts := func() Options {
				home := t.TempDir()
				part := func(v any) string {
					b, _ := json.Marshal(v)
					return base64.RawURLEncoding.EncodeToString(b)
				}
				token := part(obj{"alg": "none"}) + "." + part(obj{"email": "a@example.invalid", "exp": time.Now().Add(time.Hour).Unix(),
					"https://api.openai.com/auth": obj{"chatgpt_plan_type": "plus", "chatgpt_user_id": "u", "chatgpt_account_id": "a"}}) + ".c2ln"
				login, _ := json.Marshal(obj{"auth_mode": "chatgpt", "last_refresh": time.Now().UTC().Format(time.RFC3339),
					"tokens": obj{"id_token": token, "access_token": token, "refresh_token": "r", "account_id": "a"}})
				if err := os.WriteFile(filepath.Join(home, "auth.json"), login, 0600); err != nil {
					t.Fatal(err)
				}
				return Options{Profile: provider.Profile{Home: home, AccountID: "test"}, BinaryPath: c.script}
			}
			args := []string{"-c", `model_provider="fixture"`, "-c", fmt.Sprintf(`chatgpt_base_url="%s/backend-api"`, c.url),
				"-c", fmt.Sprintf(`model_providers.fixture={name="fixture",base_url="%s/v1",wire_api="responses",requires_openai_auth=true,supports_websockets=false,request_max_retries=0,stream_max_retries=0}`, c.url)}

			p, err := open(t.Context(), opts(), "fixture", args...)
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			_, err = managed(p).Run(t.Context(), adapter.Request{AccountID: "test", SessionID: "one", Model: "gpt-6.3-astra", Input: "hello"}, provider.Handlers{})
			if !errors.Is(err, c.turn) {
				t.Error("a turn:", err)
			}

			_, err = open(t.Context(), opts(), "openai", args...)
			if err == nil || c.launch != nil && !errors.Is(err, c.launch) || c.launch == nil && (errors.Is(err, provider.ErrLoginRefused) || errors.Is(err, provider.ErrLoginServer)) {
				t.Error("the start:", err)
			}
		})
	}
}
