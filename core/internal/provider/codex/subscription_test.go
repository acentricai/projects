package codex

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
)

// Script native replies through the real multiplexing and notification path.
func rpcScript(t *testing.T, replies ...string) *server {
	t.Helper()
	s := &server{pending: map[int]chan packet{}, done: make(chan struct{}), writes: make(chan []byte), login: make(chan packet, 8)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(s.done)
		for _, result := range replies {
			select {
			case data := <-s.writes:
				var req packet
				if json.Unmarshal(data, &req) != nil || !s.route(packet{ID: req.ID, Result: json.RawMessage(result)}) {
					t.Error("RPC routing failed")
					return
				}
			case <-t.Context().Done():
				return
			}
		}
		<-t.Context().Done()
	}()
	t.Cleanup(func() { <-done })
	return s
}

func TestCatalogPages(t *testing.T) {
	first := `{"data":[{"model":"gpt-6.3-astra","isDefault":true,"supportedReasoningEfforts":[{"reasoningEffort":"persistent"},{"reasoningEffort":"high"},{"reasoningEffort":"disabled"},{"reasoningEffort":"ultra"}],"serviceTiers":[{"id":"priority"},{"id":"ultrafast"}]},{"model":"unknown"}],"nextCursor":"next"}`
	last := `{"data":[{"model":"gpt-6.3-astra"},{"model":"gpt-6-sol","hidden":true},{"model":"gpt-6-luna"}]}`
	ms, err := listModels(t.Context(), rpcScript(t, first, last))
	if err != nil || len(ms) != 2 || !ms[0].IsDefault || ms[1].ID != "gpt-6-luna" {
		t.Fatalf("catalog: %v %v", ms, err)
	}
	c := ms[0].Capabilities
	if c.Persistent.Supported == nil || !*c.Persistent.Supported || !slices.Equal(c.Reasoning.Levels, []provider.Reasoning{"high"}) || !slices.Equal(c.Speed.Modes, []provider.Speed{"standard", "fast"}) || c.Speed.Descriptions["fast"] == "" {
		t.Fatalf("capabilities: %+v", c)
	}
	if ms[1].Capabilities.Reasoning.Levels != nil || ms[1].Capabilities.Speed.Modes != nil {
		t.Fatal("invented missing choices")
	}
	if _, err = listModels(t.Context(), rpcScript(t, first, first)); !errors.Is(err, ErrProtocol) {
		t.Fatal("cursor cycle")
	}
}

func TestBrowserLoginBinding(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	load := func() *Provider {
		prof, err := acquire(home, "a", "openai")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { prof.lock.Close() })
		return &Provider{account: "a", profile: prof, modelProvider: "openai"}
	}
	p := load()
	const account = `{"account":{"type":"chatgpt","email":"fixture@example.invalid","planType":"pro"},"userId":"1","workspaceRouting":{"chatgptAccountId":"a"}}`
	s := rpcScript(t, `{"type":"chatgpt","loginId":"one","authUrl":"https://auth.openai.com/test"}`, account)
	c, err := p.beginLogin(ctx, s, provider.SignInBrowser)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"stale", "one"} {
		if !s.route(packet{Method: "account/login/completed", Params: json.RawMessage(`{"success":true,"loginId":"` + id + `"}`)}) {
			t.Fatal("notification dropped")
		}
	}
	if _, err = c.Finish(ctx, provider.SignInInput{Code: "invalid"}); !errors.Is(err, provider.ErrSignInInput) {
		t.Fatal(err)
	}
	a, err := c.Finish(ctx, provider.SignInInput{})
	if err != nil || a.ID != "a" || a.Plan != "pro" {
		t.Fatal("incorrect account")
	}
	c.Cleanup()
	p.profile.lock.Close()
	p = load()
	s = rpcScript(t, account, `{"account":{"type":"chatgpt","email":"fixture@example.invalid"},"userId":"1","workspaceRouting":{"chatgptAccountId":"b"}}`, `{"account":null}`)
	if _, err = p.readAccount(ctx, s); err != nil {
		t.Fatal(err)
	}
	if _, err = p.readAccount(ctx, s); !errors.Is(err, provider.ErrLogin) {
		t.Fatal("accepted workspace change")
	}
	if _, err = p.readAccount(ctx, s); !errors.Is(err, provider.ErrNotSignedIn) {
		t.Fatal(err)
	}
}

func TestManagedSignInOptions(t *testing.T) {
	o := Options{Profile: provider.Profile{Home: t.TempDir(), AccountID: "local"}}
	for _, flow := range []provider.SignInFlow{"", provider.SignInBrowser, provider.SignInDeviceCode} {
		o.SignInFlow = flow
		a, err := NewAuthenticator(o)
		if err != nil {
			t.Fatal(err)
		}
		a.Close()
	}
	o.SignInFlow = provider.SignInCode
	if _, err := NewAuthenticator(o); !errors.Is(err, provider.ErrInvalidRequest) {
		t.Fatal("accepted paste-code flow", err)
	}
	o.SignInFlow = provider.SignInDeviceCode
	o.Mode = provider.ProfileDevice
	if _, err := NewAuthenticator(o); !errors.Is(err, provider.ErrUnsupported) {
		t.Fatal("accepted managed login on device profile", err)
	}
}

func TestDeviceCodeChallengeValidation(t *testing.T) {
	const valid = "https://auth.openai.com/codex/device"
	for _, tc := range []struct{ kind, url, code string }{
		{"chatgptDeviceCode", valid, ""},
		{"chatgptDeviceCode", valid, "bad\ncode"},
		{"chatgptDeviceCode", "https://auth.openai.com.example.invalid", "TEST-1234"},
		{"chatgptDeviceCode", "http://auth.openai.com", "TEST-1234"},
		{"chatgpt", valid, "TEST-1234"},
	} {
		msg, _ := json.Marshal(obj{"type": tc.kind, "verificationUrl": tc.url, "userCode": tc.code, "loginId": "one"})
		s := rpcScript(t, string(msg), `{"status":"canceled"}`)
		c, err := (&Provider{}).beginLogin(t.Context(), s, provider.SignInDeviceCode)
		c.Cleanup()
		if !errors.Is(err, provider.ErrAuth) {
			t.Fatal("accepted invalid challenge", err)
		}
	}
}
