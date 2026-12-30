package api

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
)

// Run the real authenticators against stand-in CLIs. As in
// claude.TestManagedLoginAndReconnect, replacing the organization changes
// the identity, even with the same email address.
func providerFixture(t *testing.T) string {
	dir := t.TempDir()
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x64"
	}
	sdk := "claude/node_modules/@anthropic-ai/claude-agent-sdk"
	native := sdk + "-" + runtime.GOOS + "-" + arch
	write := func(name, body string) {
		path := filepath.Join(dir, name)
		check(t, os.MkdirAll(filepath.Dir(path), 0700))
		check(t, os.WriteFile(path, []byte(body), 0700))
	}
	for _, pkg := range []string{sdk, native} {
		write(pkg+"/package.json", `{"version":"`+provider.ClaudeVersion+`"}`)
	}
	write("node/bin/node", "#!/bin/sh\nexit 1\n")
	write("claude/host.mjs", "")
	write(native+"/claude", `#!/bin/sh
set -eu
file="$CLAUDE_CONFIG_DIR/login"
case "$*" in
 'auth status --json')
 if ! test -f "$file"; then echo '{"loggedIn":false}'; exit 1; fi
 printf '{"loggedIn":true,"email":"fixture@example.invalid","orgId":"%s","authMethod":"claude.ai","apiProvider":"firstParty","subscriptionType":"max"}\n' "$(cat "$file")" ;;
 'auth login --claudeai')
 echo 'https://claude.ai/oauth/authorize?test=1'
 echo 'Paste code here'
 read -r code
 if test "$code" = retry; then echo 'Paste code here'; read -r code; fi
 echo "$code" >"$file" ;;
 'auth logout') rm "$file" ;;
 *) exit 2 ;;
esac
`)
	write("agy/agy", `#!/bin/sh
set -eu
test "$AGY_CLI_FORCE_FILE_TOKEN_STORAGE" = 1
case "$*" in
 --version) echo `+provider.AntigravityVersion+` ;;
 'login --status') test -f "$HOME/login" ;;
 'login --no-browser')
 echo 'https://accounts.google.com/o/oauth2/auth?test=1'
 read -r code
 test "$code" = accepted
 touch "$HOME/login" ;;
 logout) rm "$HOME/login" ;;
 *) exit 2 ;;
esac
`)
	return dir
}

type accountAPI struct {
	open      func()
	close     func()
	call      func(label, method, path, body string, status int, out any)
	read      func(label string) api.AccountSettings
	wait      func(status api.AccountLoginStatus) api.AccountSettings
	connected func(bool)
	state     string
	providers string
}

func accountServer(t *testing.T) accountAPI {
	db := storetest.Open(t, events.Schema, accounts.Schema, team.Schema, loop.Schema)
	state, providers := storetest.Dir(t), providerFixture(t)
	log := events.New()
	mux := http.NewServeMux()
	var profiles *accounts.Service
	open := func() {
		s, err := accounts.Open(t.Context(), db, log, state, providers)
		check(t, err)
		t.Cleanup(s.Close)
		profiles = s
		mux = http.NewServeMux()
		for _, handlers := range []Handlers{Accounts(db, s), Clients(s.DropClient)} {
			for p, h := range handlers {
				mux.HandleFunc(p, h)
			}
		}
	}
	open()
	call := func(label, method, path, body string, status int, out any) {
		t.Helper()
		r := httptest.NewRequest(method, "/v1/"+path, strings.NewReader(body))
		if label != "" {
			r.Header.Set(api.ClientHeader, label)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: got %d, want %d", method, path, w.Code, status)
		}
		if strings.Contains(w.Body.String(), state) {
			t.Fatal("response leaked the profile path")
		}
		if out != nil {
			check(t, json.Unmarshal(w.Body.Bytes(), out))
		}
	}
	read := func(label string) api.AccountSettings {
		var out api.AccountSettings
		call(label, "GET", "accounts", "", 200, &out)
		return out
	}
	// No polling. A missing Touch on the way to any stable state is a bug.
	wait := func(status api.AccountLoginStatus) api.AccountSettings {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			next := log.Next()
			out := read("one")
			if out.Login == nil && status == "" || out.Login != nil && out.Login.Status == status {
				return out
			}
			select {
			case <-next:
			case <-deadline:
				t.Fatalf("no change to %q", status)
			}
		}
	}
	connected := func(want bool) {
		t.Helper()
		check(t, db.Read(t.Context(), func(tx *store.Tx) error {
			ok, err := profiles.Connected(tx)
			if ok != want {
				t.Errorf("setup connected = %t", ok)
			}
			return err
		}))
	}
	return accountAPI{open, func() { profiles.Close() }, call, read, wait, connected, state, providers}
}

func TestAntigravityLogin(t *testing.T) {
	f := accountServer(t)
	call, wait := f.call, f.wait
	call("one", "POST", "account-logins", `{"provider":"antigravity"}`, 204, nil)
	login := wait(api.AccountWaiting).Login
	if login.Provider != api.Antigravity || !strings.HasPrefix(login.URL, "https://accounts.google.com/") {
		t.Fatal("wrong provider challenge")
	}
	call("one", "POST", "account-logins/"+login.ID, `{"code":"accepted"}`, 204, nil)
	out := wait("")
	if len(out.Accounts) != 1 || out.Accounts[0].State != api.Connected || out.Accounts[0].Name != "Antigravity" {
		t.Fatal("missing signed-in Antigravity account")
	}
	var a api.Account
	path := "accounts/" + string(out.Accounts[0].ID)
	call("one", "POST", path+"/sign-out", "", 200, &a)
	if a.State != api.SignedOut {
		t.Fatal("not signed out")
	}
}

func TestManagedAccounts(t *testing.T) {
	f := accountServer(t)
	call, read, wait, connected := f.call, f.read, f.wait, f.connected
	const start = `{"provider":"claude"}`
	call("", "POST", "account-logins", start, 400, nil)
	call("one", "POST", "account-logins", start, 204, nil)
	first := wait(api.AccountWaiting)
	if len(first.Accounts) != 0 || first.Login.URL == "" || first.Login.ExpiresAt.IsZero() {
		t.Fatal("missing challenge or visible temporary profile")
	}
	if other := read("two"); other.Login != nil || len(other.Accounts) != 0 {
		t.Fatal("another client saw the login")
	}
	call("two", "POST", "account-logins", start, 409, nil)
	call("two", "POST", "account-logins/"+first.Login.ID, `{"code":"test"}`, 409, nil)
	call("", "DELETE", "clients/one", "", 204, nil)
	if files, err := os.ReadDir(filepath.Join(f.state, "accounts")); err != nil || len(files) != 0 {
		t.Fatal("revoked login left native state", err)
	}
	call("one", "POST", "account-logins", start, 204, nil)
	login := "account-logins/" + wait(api.AccountWaiting).Login.ID
	call("one", "DELETE", "account-logins/"+first.Login.ID, "", 204, nil)
	for _, bad := range []string{" ", "a\nb", "a\x00b", strings.Repeat("a", 4097)} {
		body, err := json.Marshal(api.AccountCode{Code: bad})
		check(t, err)
		call("one", "POST", login, string(body), 400, nil)
	}
	call("one", "POST", login, `{"code":"retry"}`, 204, nil)
	if wait(api.AccountWaiting).Login.Problem != "invalid_code" {
		t.Fatal("missing retry")
	}
	call("one", "POST", login, `{"code":"org1"}`, 204, nil)
	out := wait("")
	if len(out.Accounts) != 1 || out.Accounts[0].State != api.Connected || out.Accounts[0].Email != "fixture@example.invalid" {
		t.Fatal("account missing after sign-in")
	}
	k := string(out.Accounts[0].ID)
	f.close()
	f.open()
	connected(true)
	call("two", "DELETE", "accounts/"+k, "", 409, nil)
	if a := read("two").Accounts[0]; a.State != api.Unverified || a.Email != "" || a.Plan != "" {
		t.Fatal("identity was persisted")
	}
	var a api.Account
	call("two", "GET", "accounts/"+k, "", 200, &a)
	if a.State != api.Connected || a.Plan != "max" {
		t.Fatal("identity did not refresh")
	}
	reconnect := `{"provider":"claude","account":"` + k + `"}`
	call("one", "POST", "account-logins", reconnect, 400, nil)
	call("one", "POST", "accounts/"+k+"/sign-out", "", 200, nil)
	connected(false)
	call("one", "POST", "account-logins", reconnect, 204, nil)
	call("one", "POST", "account-logins/"+wait(api.AccountWaiting).Login.ID, `{"code":"org2"}`, 204, nil)
	out = wait(api.AccountFailed)
	if out.Login.URL != "" || out.Accounts[0].State != api.IdentityMismatch || out.Accounts[0].Email != "" {
		t.Fatal("an identity swap was not isolated")
	}
	call("one", "POST", "accounts/"+k+"/sign-out", "", 409, nil)
	call("one", "DELETE", "accounts/"+k, "", 409, nil)
	// The stub CLI reports a signed-out profile only after its own state is gone.
	home := filepath.Join(f.state, "accounts", k)
	check(t, os.Remove(filepath.Join(home, "login")))
	for range 2 {
		call("one", "DELETE", "accounts/"+k, "", 204, nil)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) || len(read("one").Accounts) != 0 {
		t.Fatal("retired profile remains")
	}

}

func TestAccountEdits(t *testing.T) {
	db := storetest.Open(t, events.Schema, accounts.Schema)
	s, err := accounts.Open(t.Context(), db, events.New(), storetest.Dir(t), t.TempDir())
	check(t, err)
	defer s.Close()
	mux := http.NewServeMux()
	for pattern, h := range Accounts(db, s) {
		mux.HandleFunc(pattern, h)
	}
	call := func(method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/v1/accounts"+path, strings.NewReader(body))
		req.Header.Set(api.KeyHeader, "first")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s: got %d want %d", method, path, w.Code, status)
		}
		return w
	}
	var a api.Account
	check(t, json.Unmarshal(call("POST", "", `{"name":"Test","provider":"claude"}`, 200).Body.Bytes(), &a))
	path := "/" + string(a.ID)
	call("POST", "", `{"name":"Changed","provider":"claude"}`, 409)
	for _, bad := range []string{`null`, `{"revision":1}`, `{"revision":1,"tokens":null}`, `{"revision":1,"tokens":1.5}`} {
		call("PUT", path+"/compaction", bad, 400)
	}
	call("PUT", path+"/compaction", `{"revision":1,"tokens":120000}`, 200)
	var conflict struct {
		Current api.Account `json:"current"`
	}
	check(t, json.Unmarshal(call("PATCH", path, `{"name":"Stale","revision":1}`, 409).Body.Bytes(), &conflict))
	if conflict.Current.Name != "Test" || conflict.Current.Compaction != 120000 || conflict.Current.Revision != 2 {
		t.Fatal("wrong stale edit response")
	}
	call("PATCH", path, `{"name":"Updated","revision":2}`, 200)
}
