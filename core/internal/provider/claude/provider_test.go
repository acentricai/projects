package claude

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
	"github.com/acentricai/projects/core/internal/provider/internal/session"
)

// No SDK, keychain or network needed for profile and lifecycle tests.
func testProfile(t *testing.T) Options {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "node_modules", "@anthropic-ai", "claude-agent-sdk")
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x64"
	}
	for _, pkg := range []string{dir, dir + "-" + runtime.GOOS + "-" + arch} {
		if err := os.MkdirAll(pkg, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pkg, "package.json"), []byte(`{"version":"`+provider.ClaudeVersion+`"}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"node", "host.mjs"} {
		if err := os.WriteFile(filepath.Join(root, file), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", root)
	return Options{Profile: provider.Profile{AccountID: "a", Home: t.TempDir()}, SDKDir: root}
}

func TestProfile(t *testing.T) {
	ctx := t.Context()
	opts := testProfile(t)
	p, err := open(ctx, opts, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if _, err := open(ctx, opts, "fixture"); !errors.Is(err, ErrProfileBusy) {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := managed(p).Run(ctx, adapter.Request{AccountID: "a", SessionID: "one", Model: "test", Input: "test"}, provider.Handlers{}); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}

func TestSessionValidation(t *testing.T) {
	ctx := t.Context()
	opts := testProfile(t)
	native, err := open(ctx, opts, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer native.Close()
	p := managed(native)
	req := adapter.Request{AccountID: "a", SessionID: "one", Model: "model", Input: "prompt"}
	path := filepath.Join(filepath.Dir(p.work()), session.Digest(req.SessionID)+".json")
	bad := req
	bad.Tools = []provider.Tool{{Name: "bad name", InputSchema: json.RawMessage(`{}`)}}
	if _, err := p.Run(ctx, bad, provider.Handlers{}); err == nil {
		t.Fatal("invalid tool accepted")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invalid input marked pending")
	}
	if _, err := native.CreateSession(ctx, provider.SessionConfig{ID: req.SessionID, Model: req.Model}); err != nil {
		t.Fatal(err)
	}
	if err := checkpoint.Write(path, map[string]string{"Config": "different", "Session": "prior", "Last": "message"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Run(ctx, req, provider.Handlers{}); !errors.Is(err, ErrConfigChanged) {
		t.Fatal(err)
	}
	if err := p.Rollback(ctx, "one"); err == nil {
		t.Fatal("healthy session rolled back")
	}
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Run(ctx, req, provider.Handlers{}); !errors.Is(err, ErrSessionLost) {
		t.Fatal(err)
	}
	cancelled, stop := context.WithCancel(ctx)
	stop()
	if _, err := p.Run(cancelled, req, provider.Handlers{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// accounts closes a provider that is not nil, also after an error.
func TestNewFailure(t *testing.T) {
	if p, err := New(t.Context(), Options{}); err == nil || p != nil {
		t.Fatal(p, err)
	}
}
