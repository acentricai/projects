package antigravity

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
	"github.com/acentricai/projects/core/internal/provider/internal/session"
)

// An empty, file-only profile cannot use the device login.
func TestUnsignedACP(t *testing.T) {
	if os.Getenv("SYSTEM_TESTS") != "1" {
		t.Skip("requires agy " + provider.AntigravityVersion)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	p, err := open(ctx, Options{Profile: provider.Profile{AccountID: "demo", Home: t.TempDir()}}, provider.AntigravityVersion)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if _, err = p.Account(ctx); !errors.Is(err, provider.ErrNotSignedIn) {
		t.Fatal("wrong login status", err)
	}
	_, err = (adaptertest.Managed{Provider: p}).Run(ctx, adapter.Request{AccountID: "demo", SessionID: "unsigned", Model: "unavailable-fixture-only", Input: "unsigned"}, provider.Handlers{})
	if !errors.Is(err, provider.ErrLoginRefused) {
		t.Fatalf("expected signed-out profile, got %v", err)
	}
}

// The login server is down when agy has to renew the login. That is not a sign-out.
func TestLoginServerDown(t *testing.T) {
	if os.Getenv("SYSTEM_TESTS") != "1" {
		t.Skip("requires agy " + provider.AntigravityVersion)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	home := t.TempDir()
	p, err := open(ctx, Options{Profile: provider.Profile{AccountID: "demo", Home: home}}, provider.AntigravityVersion)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	p.env = append(p.env, "HTTPS_PROXY=http://127.0.0.1:1")
	dir := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "antigravity-oauth-token"), []byte(`{"token":{"access_token":"a","token_type":"Bearer","refresh_token":"r","expiry":"2026-01-01T00:00:00Z"},"auth_method":"consumer"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Account(ctx); !errors.Is(err, provider.ErrLoginServer) || errors.Is(err, provider.ErrLogin) {
		t.Fatal(err)
	}
	_, err = (adaptertest.Managed{Provider: p}).Run(ctx, adapter.Request{AccountID: "demo", SessionID: "down", Model: "unavailable-fixture-only", Input: "down"}, provider.Handlers{})
	if !errors.Is(err, provider.ErrLoginRefused) {
		t.Fatal(err)
	}
}

func TestCrashRecovery(t *testing.T) {
	adaptertest.Crash(t, fixtureRequest("run"), func(t *testing.T, first bool) (string, func() int32) {
		script := fixtureScript(t, t.TempDir())
		return script, func() int32 {
			b, err := os.ReadFile(script + ".calls")
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			return int32(len(b))
		}
	}, func(t *testing.T, home, script string) adaptertest.Provider {
		return openFixture(t, Options{Profile: provider.Profile{Home: home, AccountID: "demo"}, BinaryPath: script})
	})
}

func TestCheckpointCorruption(t *testing.T) {
	home := t.TempDir()
	script := fixtureScript(t, home)
	r := fixtureRequest("resume")
	adaptertest.Corruption(t, r, filepath.Join(session.Dir(home), session.Digest(r.SessionID)+".json"), false, func() (adaptertest.Provider, error) {
		return openFixture(t, Options{Profile: provider.Profile{Home: home, AccountID: "demo"}, BinaryPath: script}), nil
	})
}

func TestSettingsCrash(t *testing.T) {
	adaptertest.SettingsCrash(t, fixtureRequest("run"), fixtureScript(t, t.TempDir()), func(t *testing.T, home, script string) adaptertest.Provider {
		return openFixture(t, Options{Profile: provider.Profile{Home: home, AccountID: "demo"}, BinaryPath: script})
	})
}
