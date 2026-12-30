package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
)

// Run the fake GitHub in-process so device polling uses simulated time.
type transport http.HandlerFunc

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		defer r.Body.Close()
	}
	w := httptest.NewRecorder()
	f(w, r)
	return w.Result(), nil
}

func service(t *testing.T, server transport) *Service {
	db := storetest.Open(t, events.Schema, Schema)
	g := New(t.Context(), db, events.New(), Production)
	g.http.Transport = server
	t.Cleanup(g.Close)
	return g
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func settings(t *testing.T, g *Service) Settings {
	t.Helper()
	s, err := g.Settings(t.Context(), "client")
	must(t, err)
	return s
}

func TestRenewableDeviceLogin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var polls, refreshes atomic.Int32
		var times []time.Time
		g := service(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/login/device/code":
				if got := r.FormValue("scope"); got != "repo workflow read:user read:org write:packages offline_access" {
					t.Errorf("unexpected GitHub OAuth request %q", got)
				}
				fmt.Fprint(w, `{"device_code":"device","user_code":"TEST-ONLY","verification_uri":"https://github.com/login/device","expires_in":900,"interval":1}`)
			case "/login/oauth/access_token":
				if r.FormValue("grant_type") == "refresh_token" {
					refreshes.Add(1)
					if r.FormValue("refresh_token") == "next" {
						fmt.Fprint(w, `{"scope":"repo,delete_repo","access_token":"too-broad","expires_in":3600}`)
						return
					}
					if r.FormValue("refresh_token") != "renew" {
						t.Error("wrong refresh token")
					}
					fmt.Fprint(w, `{"access_token":"updated","refresh_token":"next","expires_in":3600}`)
					return
				}
				times = append(times, time.Now())
				switch polls.Add(1) {
				case 1:
					fmt.Fprint(w, `{"error":"authorization_pending"}`)
				case 2:
					fmt.Fprint(w, `{"error":"slow_down"}`)
				case 3:
					fmt.Fprint(w, `{"scope":"read:org,read:user,repo,workflow,write:packages","access_token":"initial","refresh_token":"renew","expires_in":1}`)
				default:
					fmt.Fprint(w, `{"error":"access_denied"}`)
				}
			case "/user":
				fmt.Fprint(w, `{"id":42,"login":"fixture"}`)
			default:
				w.WriteHeader(404)
			}
		})
		ctx := t.Context()
		start := time.Now()
		req, cancel := context.WithCancel(ctx)
		must(t, g.Start(req, "client", ""))
		cancel()
		synctest.Wait()
		if s := settings(t, g); s.Login == nil || s.Login.Status != "waiting" {
			t.Fatal("challenge did not survive request")
		}
		time.Sleep(8 * time.Second)
		synctest.Wait()
		s := settings(t, g)
		if s.Login != nil || len(s.Accounts) != 1 || s.Accounts[0].Login != "fixture" || len(times) != 3 {
			t.Fatal("device exchange failed")
		}
		for i, n := range []time.Duration{1, 2, 8} {
			if times[i].Sub(start) != n*time.Second {
				t.Fatal("wrong delay after pending or slow_down")
			}
		}
		id := s.Accounts[0].ID
		for range 2 {
			if token, err := g.token(ctx, id, ""); err != nil || token != "updated" {
				t.Fatal("credential renewal failed", err)
			}
		}
		if refreshes.Load() != 1 {
			t.Fatal("refresh token reused")
		}
		must(t, g.Start(ctx, "client", ""))
		time.Sleep(time.Second)
		synctest.Wait()
		for range 2 {
			s := settings(t, g)
			if s.Login == nil || s.Login.Problem != "declined" || s.Login.UserCode != "" || len(s.Accounts) != 1 || s.Accounts[0].ID != id {
				t.Fatal("wrong result after denial")
			}
		}
		if token, err := g.token(ctx, id, "updated"); token != "" || !errors.Is(err, errReconnect) {
			t.Fatal("refresh accepted an unrequested permission")
		}
		if env, err := g.Environment(ctx); err != nil || len(env) != 0 {
			t.Fatal("unexpected grant exposed to a command")
		}
	})
}

func TestIdentityOnlyUpgrade(t *testing.T) {
	ctx := t.Context()
	g := service(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"id":42,"login":"fixture"}`)
	})
	must(t, g.db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO github(id,user_id,login,connected_at,access_token,refresh_token) VALUES('existing',42,'fixture',10,'identity','')`)
		return err
	}))
	connected := func(want bool) {
		t.Helper()
		must(t, g.db.Read(ctx, func(tx *store.Tx) error {
			got, err := Connected(tx)
			if got != want {
				t.Errorf("setup reports connected=%t", got)
			}
			return err
		}))
	}
	connected(false)
	if env, err := g.Environment(ctx); err != nil || len(env) != 0 {
		t.Fatal("identity token exposed")
	}
	if _, err := g.save(ctx, grant{AccessToken: "bad", Scope: "public_repo,read:user"}, ""); err == nil {
		t.Fatal("insufficient scope accepted")
	}
	id, err := g.save(ctx, grant{AccessToken: "repo-test", Scope: "read:user, repo", RefreshToken: "private"}, "")
	if err != nil || id != "existing" || !settings(t, g).Accounts[0].Connected {
		t.Fatal("upgrade failed", err)
	}
	connected(true)
	if _, err := g.save(ctx, grant{AccessToken: "too-broad", Scope: "repo,workflow,admin:org"}, id); err == nil {
		t.Fatal("reconnect accepted an unrequested permission")
	}
	env, err := g.Environment(ctx)
	if err != nil || env["GH_TOKEN"] != "repo-test" || env["GITHUB_TOKEN"] != "repo-test" || env["GIT_CONFIG_VALUE_1"] != "!gh auth git-credential" {
		t.Fatal("missing credentials or Git helper")
	}
	for _, value := range env {
		if value == "private" {
			t.Fatal("exported refresh credential")
		}
	}
}

func TestConnectionOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		g := service(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.Header.Get("Authorization") {
			case "Bearer first":
				fmt.Fprint(w, `{"id":42,"login":"first"}`)
			case "Bearer second":
				fmt.Fprint(w, `{"id":43,"login":"second"}`)
			case "Bearer third":
				fmt.Fprint(w, `{"id":44,"login":"third"}`)
			default:
				t.Error("unexpected authorization")
			}
		})
		add := func(name string) string {
			id, err := g.save(ctx, grant{Scope: "repo", AccessToken: name}, "")
			must(t, err)
			return id
		}
		first, second, third := add("first"), add("second"), add("third")
		if add("first") != first {
			t.Fatal("identity duplicated")
		}
		if err := g.Disconnect(ctx, first, third); err == nil {
			t.Fatal("accepted stale successor")
		}
		if env, err := g.Environment(ctx); err != nil || env["GH_TOKEN"] != "first" {
			t.Fatal("wrong account on tie", err)
		}
		must(t, g.Disconnect(ctx, first, second))
		if env, err := g.Environment(ctx); err != nil || env["GH_TOKEN"] != "second" {
			t.Fatal("disconnected credential still exported", err)
		}
	})
}

func TestDropClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		g := service(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/login/device/code":
				fmt.Fprint(w, `{"device_code":"private","user_code":"TEST-ONLY","verification_uri":"https://github.com/login/device","expires_in":60}`)
			case "/login/oauth/access_token":
				fmt.Fprint(w, `{"access_token":"approved","scope":"repo"}`)
			case "/user":
				fmt.Fprint(w, `{"id":42,"login":"fixture"}`)
			}
		})
		must(t, g.Start(ctx, "client", ""))
		synctest.Wait()
		must(t, g.DropClient(ctx, "other"))
		if settings(t, g).Login == nil {
			t.Fatal("wrong client dropped the challenge")
		}
		for range 2 {
			must(t, g.DropClient(ctx, "client"))
		}
		time.Sleep(time.Minute)
		if s := settings(t, g); s.Login != nil || len(s.Accounts) != 0 {
			t.Fatal("dropped challenge survived")
		}
		must(t, g.Start(ctx, "client", ""))
		time.Sleep(2 * time.Second)
		synctest.Wait()
		must(t, g.DropClient(ctx, "client"))
		if s := settings(t, g); s.Login != nil || len(s.Accounts) != 1 || !s.Accounts[0].Connected {
			t.Fatal("drop removed a finished account")
		}
	})
}
