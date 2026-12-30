package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/github"
	"github.com/acentricai/projects/core/internal/store/storetest"
)

func TestGitHubSettings(t *testing.T) {
	// The first successful grant belongs to the owner, the others to work.
	var challenges, grants atomic.Int32
	var ended atomic.Bool
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/device/code":
			interval := 1
			if challenges.Add(1) <= 2 {
				interval = 300 // These two challenges are cancelled before approval.
			}
			fmt.Fprintf(w, `{"device_code":"private-device","user_code":"TEST-MORE","verification_uri":"https://github.com/login/device","expires_in":900,"interval":%d}`, interval)
		case "/login/oauth/access_token":
			n := grants.Add(1)
			fmt.Fprintf(w, `{"access_token":"private-%d","scope":"repo"}`, n)
		case "/user":
			switch r.Header.Get("Authorization") {
			case "Bearer private-1":
				fmt.Fprint(w, `{"id":42,"login":"example-owner"}`)
			case "Bearer private-2", "Bearer private-3":
				if ended.Load() {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				fmt.Fprint(w, `{"id":43,"login":"example-work"}`)
			case "Bearer private-4":
				fmt.Fprint(w, `{"id":43,"login":"renamed"}`)
			default:
				t.Error("unexpected credential")
				w.WriteHeader(http.StatusUnauthorized)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer remote.Close()
	db := storetest.Open(t, events.Schema, github.Schema)
	log := events.New()
	git := github.New(t.Context(), db, log, github.Endpoints{ClientID: "test-id", Site: remote.URL, API: remote.URL})
	defer git.Close()
	h := GitHub(git)
	var routes []api.Route
	for _, route := range api.Routes {
		if strings.HasPrefix(route.Path, "/v1/github") || route.Path == "/v1/clients/{client}" {
			routes = append(routes, route)
		}
	}
	s, err := build(routes, h, Clients(git.DropClient))
	check(t, err)
	client, _ := start(t, s)
	const path = "/v1/github"
	const begin = path + "/sign-in"
	call := func(label, method, route, body string, want int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, "http://core"+route, strings.NewReader(body))
		check(t, err)
		if label != "" {
			req.Header.Set(api.ClientHeader, label)
		}
		res, err := client.Do(req)
		check(t, err)
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		check(t, err)
		if res.StatusCode != want {
			t.Fatalf("%s %s: got %d, want %d", method, route, res.StatusCode, want)
		}
		if want == 200 && res.Header.Get(api.ChangeHeader) == "" {
			t.Fatal("missing change number")
		}
		if strings.Contains(string(data), "private-") || strings.Contains(string(data), "access_token") {
			t.Fatal("credential leaked in GitHub account response")
		}
		return data
	}
	view := func(label string, refresh bool) api.GitHubSettings {
		t.Helper()
		method, route := "GET", path
		if refresh {
			method, route = "POST", path+"/check"
		}
		var v api.GitHubSettings
		check(t, json.Unmarshal(call(label, method, route, "", 200), &v))
		return v
	}
	// React to the same change notifications as the browser.
	wait := func(status api.GitHubLoginStatus) api.GitHubSettings {
		t.Helper()
		timeout := time.After(5 * time.Second)
		for {
			next := log.Next()
			v := view("a", false)
			if v.Login == nil && status == "" || v.Login != nil && v.Login.Status == status {
				return v
			}
			select {
			case <-next:
			case <-timeout:
				t.Fatalf("missing sign-in state %q", status)
			}
		}
	}
	call("a", "GET", path+"/picture/missing", "", 404)
	call("", "POST", begin, "{}", 400)
	call("a", "POST", begin, `{"account":"missing"}`, 404)
	call("a", "POST", begin, "{}", 204)
	pending := wait(api.GitHubWaiting)
	if pending.Login.UserCode != "TEST-MORE" || view("b", false).Login != nil {
		t.Fatal("browser challenge isolation")
	}
	call("b", "POST", begin, "{}", 409)
	cancel := begin + "/" + pending.Login.ID
	call("b", "DELETE", cancel, "", 204)
	wait(api.GitHubWaiting)
	call("a", "DELETE", cancel, "", 204)
	if len(wait("").Accounts) != 0 {
		t.Fatal("cancelled sign-in published a login")
	}
	call("a", "POST", begin, "{}", 204)
	wait(api.GitHubWaiting)
	for range 2 {
		call("", "DELETE", "/v1/clients/a", "", 204)
	}
	if view("a", false).Login != nil {
		t.Fatal("revoked challenge survived")
	}
	call("a", "POST", begin, "{}", 204)
	state := wait("")
	if len(state.Accounts) != 1 || !state.Accounts[0].Connected || !strings.HasSuffix(state.AccessURL, "/settings/connections/applications/test-id") {
		t.Fatal("missing GitHub account, change or access link")
	}
	first := state.Accounts[0].ID
	remove := path + "/" + first
	call("a", "DELETE", remove, "", 409)
	call("a", "POST", begin, `{"account":"`+first+`"}`, 204)
	if v := wait(api.GitHubFailed); v.Login.Problem != "wrong_github" || len(v.Accounts) != 1 {
		t.Fatal("wrong reconnect identity accepted")
	}
	call("a", "POST", begin, "{}", 204)
	after := wait("")
	if len(after.Accounts) != 2 || after.Accounts[0].ID != first || after.Accounts[1].Name != "example-work" {
		t.Fatal("account ordering")
	}
	second := after.Accounts[1].ID
	ended.Store(true)
	if !view("a", false).Accounts[1].Connected || view("a", true).Accounts[1].Connected {
		t.Fatal("expected check, not local read, to detect ended access")
	}
	call("b", "DELETE", remove+"?next="+second, "", 409)
	call("a", "POST", begin, `{"account":"`+second+`"}`, 204)
	if v := wait(""); len(v.Accounts) != 2 || v.Accounts[1].ID != second || !v.Accounts[1].Connected || v.Accounts[1].Name != "renamed" {
		t.Fatal("lost identity on reconnect")
	}
	env, err := git.Environment(t.Context())
	check(t, err)
	if env["GH_TOKEN"] != "private-1" {
		t.Fatal("second login displaced first credential")
	}
	call("b", "DELETE", remove+"?next=stale", "", 409)
	call("b", "DELETE", remove+"?next="+second, "", 204)
	call("a", "DELETE", path+"/"+second, "", 409)
	env, err = git.Environment(t.Context())
	check(t, err)
	if env["GH_TOKEN"] != "private-4" || len(view("a", false).Accounts) != 1 {
		t.Fatal("new commands should use remaining account")
	}
}
