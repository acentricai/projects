package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

func TestDeviceCredentialsAndIdentity(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	prof, err := acquire(home, "a", "openai/device")
	if err != nil {
		t.Fatal(err)
	}
	defer prof.lock.Close()
	p := &Provider{account: "a", modelProvider: "openai", device: true, profile: prof}
	const a = `{"account":{"type":"chatgpt","email":"test@example.invalid","planType":"pro"},"userId":"1","workspaceRouting":{"chatgptAccountId":"one"}}`
	const b = `{"account":{"type":"chatgpt","email":"test@example.invalid"},"userId":"2","workspaceRouting":{"chatgptAccountId":"one"}}`
	const token = `{"authMethod":"chatgpt","authToken":"fixture-access"}`
	result, err := p.readTokens(ctx, rpcScript(t, a, token, a), "one", true)
	if err != nil || result["accessToken"] != "fixture-access" || result["chatgptAccountId"] != "one" || result["chatgptPlanType"] != "pro" {
		t.Fatal("could not acquire the device access token", err)
	}
	for _, tc := range []struct {
		previous string
		replies  []string
	}{
		{"two", []string{a}},
		{"one", []string{a, token, b}},
		{"one", []string{a, `{"authMethod":"apikey","authToken":"fixture"}`}},
		{"", []string{`{"account":null}`}},
		{"", []string{b}},
	} {
		if data, err := p.readTokens(ctx, rpcScript(t, tc.replies...), tc.previous, true); data != nil || !errors.Is(err, provider.ErrLogin) {
			t.Fatal("allowed invalid device login", err)
		}
	}
	data, err := os.ReadFile(prof.index)
	if err != nil || bytes.Contains(data, []byte("fixture-access")) || bytes.Contains(data, []byte("test@example.invalid")) {
		t.Fatal("invalid device checkpoint", err)
	}
	prof.lock.Close()
	if _, err := acquire(home, "a", "openai"); !errors.Is(err, ErrIsolation) {
		t.Fatal("device profile opened as managed", err)
	}
}

func TestDeviceRefreshRPC(t *testing.T) {
	s := &server{writes: make(chan []byte)}
	req := packet{Method: "account/chatgptAuthTokens/refresh", ID: json.RawMessage("17"), Params: json.RawMessage(`{"previousAccountId":"a"}`)}
	if s.route(req) {
		t.Fatal("managed server accepted external refresh")
	}
	s.refresh = make(chan packet, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	go s.refreshLoop(ctx, func(_ context.Context, previous string) (obj, error) {
		if previous != "a" {
			return nil, errors.New("private error data")
		}
		return obj{"accessToken": "fixture"}, nil
	})
	for _, ok := range []bool{true, false} {
		if !s.route(req) {
			t.Fatal("refresh rejected")
		}
		select {
		case raw := <-s.writes:
			var response packet
			if json.Unmarshal(raw, &response) != nil || string(response.ID) != "17" || (response.Error == nil) != ok || bytes.Contains(raw, []byte("private error data")) || bytes.Contains(raw, []byte("fixture")) != ok {
				t.Fatal("unexpected refresh reply")
			}
		case <-ctx.Done():
			t.Fatal("refresh timeout")
		}
		req.Params = json.RawMessage(`{"previousAccountId":"b"}`)
	}
}
