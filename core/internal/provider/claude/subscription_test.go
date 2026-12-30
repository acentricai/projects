package claude

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
)

func TestAliasCapabilities(t *testing.T) {
	rows, err := parseModels([]byte(`[
 {"value":"fable","resolvedModel":"claude-fable-5-2","supportsFastMode":true,"supportedEffortLevels":["high","max","ultra"]},
 {"value":"a","supportsFastMode":false,"supportsEffort":false,"supportedEffortLevels":["low"]},
 {"value":"b"},{"value":"b"},{"value":""}
 ]`))
	if err != nil || len(rows) != 3 {
		t.Fatal(err, rows)
	}
	m, ok := rows.Find("fable")
	if !ok || m.ResolvedID != "claude-fable-5-2" || !strings.Contains(m.Capabilities.Speed.Descriptions["fast"], "credits") || !slices.Equal(m.Capabilities.Reasoning.Levels, []provider.Reasoning{"high", "max"}) {
		t.Fatal(m)
	}
	a, b := rows[1].Capabilities, rows[2].Capabilities
	if !slices.Equal(a.Speed.Modes, []provider.Speed{"standard"}) || a.Reasoning.Levels == nil || len(a.Reasoning.Levels) != 0 || b.Reasoning.Levels != nil || b.Speed.Modes != nil {
		t.Fatal("unknown and explicit false merged")
	}
}

func TestManagedLoginAndReconnect(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	dir := t.TempDir()
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x64"
	}
	sdk := filepath.Join(dir, "node_modules", "@anthropic-ai", "claude-agent-sdk")
	native := sdk + "-" + runtime.GOOS + "-" + arch
	write := func(path, body string) {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, pkg := range []string{sdk, native} {
		write(filepath.Join(pkg, "package.json"), `{"version":"`+sdkVersion+`"}`)
	}
	write(filepath.Join(dir, "host.mjs"), "")
	write(filepath.Join(native, "claude"), `#!/bin/sh
set -eu
test "$CLAUDE_CONFIG_DIR" = "$(cd ../.. && pwd -P)"
test "$CLAUDE_SECURESTORAGE_CONFIG_DIR" = "$CLAUDE_CONFIG_DIR"
case "$*" in
 'auth status --json')
 if test ! -f "$CLAUDE_CONFIG_DIR/login"; then echo '{"loggedIn":false}'; exit 1; fi
 printf '{"loggedIn":true,"email":"fixture@example.invalid","orgId":"%s","authMethod":"claude.ai","apiProvider":"firstParty","subscriptionType":"max"}\n' "$(cat "$CLAUDE_CONFIG_DIR/login")" ;;
 'auth login --claudeai')
 echo 'https://claude.ai/oauth/authorize?test=1'
 echo 'Paste code here'
 read -r code
 echo "$code" >"$CLAUDE_CONFIG_DIR/login" ;;
 'auth logout') rm "$CLAUDE_CONFIG_DIR/login" ;;
 *) exit 2 ;;
esac
`)
	o := Options{Profile: provider.Profile{AccountID: "local", Home: home}, SDKDir: dir}
	processHome := t.TempDir()
	t.Setenv("HOME", processHome)
	config, err := setupProvider(ctx, o, "")
	if err != nil {
		t.Fatal(err)
	}
	wantHome := config.home
	if runtime.GOOS == "darwin" {
		wantHome = processHome
	}
	if !slices.Contains(config.env, "HOME="+wantHome) {
		t.Fatal("incorrect process home for managed credential storage")
	}
	a, err := NewAuthenticator(o)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	login := func(org string) error {
		c, err := a.StartSignIn(ctx)
		if err != nil {
			return err
		}
		user, err := a.CompleteSignIn(ctx, c.ID, provider.SignInInput{Code: org})
		if err == nil && user.Plan != "max" {
			t.Fatal("missing plan")
		}
		return err
	}
	if err = login("org1"); err != nil {
		t.Fatal(err)
	}
	p, err := New(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.CreateSession(ctx, provider.SessionConfig{ID: "old", Model: "claude-test"}); err != nil {
		t.Fatal(err)
	}
	p.Close()
	if err = a.SignOut(ctx); err != nil {
		t.Fatal(err)
	}
	if err = login("org1"); err != nil {
		t.Fatal(err)
	}
	p, err = New(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.OpenSession(ctx, "old"); err != nil {
		t.Fatal(err)
	}
	p.Close()
	if err = a.SignOut(ctx); err != nil {
		t.Fatal(err)
	}
	if err = login("org2"); !errors.Is(err, provider.ErrLogin) {
		t.Fatal("accepted another org")
	}
	if _, err = New(ctx, o); !errors.Is(err, provider.ErrLogin) {
		t.Fatal("reopened under wrong org")
	}
	if err = a.SignOut(ctx); !errors.Is(err, provider.ErrLogin) {
		t.Fatal("logged out different user")
	}
}
