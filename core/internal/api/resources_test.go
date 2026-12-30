package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/resources"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
)

func resourceServer(t *testing.T) (*Server, string, string) {
	t.Helper()
	ctx := t.Context()
	db := storetest.Open(t, events.Schema, accounts.Schema, team.Schema, resources.Schema)
	log := events.New()
	ac := accounts.New(db, log, map[string]accounts.Factory{"test": func(context.Context, provider.Profile) (provider.Provider, error) { return scripted.New(nil), nil }})
	t.Cleanup(func() { ac.Close() })
	acct, err := ac.Register(ctx, "test", "Test", storetest.Dir(t))
	check(t, err)
	group := team.New(log)
	var member team.Subject
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		m := team.NewMember{Choice: accounts.Choice{Account: acct.ID, Model: "model"}, Machine: id.New[id.Machine]()}
		root, err := group.CreateProject(tx, team.NewProject{Name: "One", Grants: accounts.Grants{acct.ID: {"model": {}}}, Manager: m})
		if err != nil {
			return err
		}
		m.Name, m.Machine = "worker", id.New[id.Machine]()
		member, err = group.CreateMember(tx, root, m)
		return err
	}))
	h := Resources(resources.New(db, log, func(*store.Tx, id.Project) (bool, error) { return true, nil }))
	var routes []api.Route
	for _, route := range api.Routes {
		if h[route.Pattern()] != nil {
			routes = append(routes, route)
		}
	}
	s, err := build(routes, h)
	check(t, err)
	project := "/v1/projects/" + string(member.Project)
	return s, project + "/resources", project + "/members/" + string(member.Member) + "/resources"
}

func TestResourceSettings(t *testing.T) {
	s, base, member := resourceServer(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-bearer" {
			http.Error(w, "fixture-bearer", 401)
			return
		}
		switch r.URL.Path {
		case "/tools":
			io.WriteString(w, `{"tools":[{"name":"copy","summary":"Copy data","stdin":true}]}`)
		case "/call":
			calls.Add(1)
			var req map[string]any
			if json.NewDecoder(r.Body).Decode(&req) != nil || req["stdin_base64"] != "/w==" || req["grant_id"] != nil {
				t.Error("bad call")
			}
			io.WriteString(w, `{"exit_code":42,"stderr_base64":"/w=="}`)
		default:
			t.Error("unexpected request")
		}
	}))
	defer server.Close()
	send := func(h http.Handler, method, path, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set(api.KeyHeader, "key")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want || strings.Contains(w.Body.String(), "fixture-bearer") {
			t.Fatalf("%s %s: status %d, want %d, or unsafe response", method, path, w.Code, want)
		}
		if path == base && method == "GET" && w.Header().Get(api.ChangeHeader) == "" {
			t.Fatal("no list cursor")
		}
		return w.Body.String()
	}
	send(s.client, "POST", base, fmt.Sprintf(`{"name":"docs","url":%q}`, server.URL), 422)
	create := fmt.Sprintf(`{"name":"docs","url":%q,"bearer_token":"fixture-bearer"}`, server.URL)
	var row api.Resource
	check(t, json.Unmarshal([]byte(send(s.client, "POST", base, create, 200)), &row))
	if row.Revision != 1 || !row.HasBearerToken || row.ToolCount != 1 {
		t.Fatal("wrong registration")
	}
	item := base + "/" + string(row.ID)
	page := send(s.client, "GET", base, "", 200)
	if !strings.Contains(page, `"ready":true`) || strings.Contains(page, `"manager"`) || strings.Contains(page, "Copy data") {
		t.Fatal("bad settings summary")
	}
	send(s.client, "GET", item, "", 404)
	send(s.client, "POST", item+"/call", `{"tool":"copy"}`, 404)
	send(s.operator, "PUT", item+"/manager", `{"use":true}`, 400)
	send(s.operator, "PUT", item+"/manager", `{"use":false,"delegate":true}`, 204)
	grant := member + "/" + string(row.ID)
	send(s.operator, "PUT", grant, "{}", 400)
	send(s.operator, "PUT", grant, "", 204)
	if !strings.Contains(send(s.operator, "GET", member, "", 200), `"docs"`) {
		t.Fatal("missing grant")
	}
	send(s.operator, "DELETE", grant, "", 204)
	var detail api.ResourceDetail
	check(t, json.Unmarshal([]byte(send(s.operator, "GET", item, "", 200)), &detail))
	if len(detail.Members) != 0 || detail.PendingRevocations != 1 || detail.Manager.Use || !detail.Manager.Delegate {
		t.Fatal("wrong policy")
	}
	send(s.operator, "POST", item+"/call", `{"tool":"copy","stdin":"","stdin_base64":""}`, 400)
	for range 2 {
		raw := send(s.operator, "POST", item+"/call", `{"tool":"copy","stdin_base64":"/w=="}`, 200)
		if !strings.Contains(raw, `"exit_code":42`) || !strings.Contains(raw, `"stderr_base64":"/w=="`) || !strings.Contains(raw, `"stdout":""`) {
			t.Fatal("lost binary or empty output")
		}
	}
	if calls.Load() != 1 {
		t.Fatal("repeated registered call")
	}
	send(s.client, "POST", item+"/refresh", `{"revision":1}`, 200)
	server.Close()
	send(s.client, "PATCH", item, `{"revision":2,"description":"offline"}`, 200)
	send(s.client, "GET", item+"/tools", "", 400)
	send(s.client, "GET", item+"/tools?revision=2", "", 409)
	if !strings.Contains(send(s.client, "GET", item+"/tools?revision=3", "", 200), "Copy data") {
		t.Fatal("missing cached tools")
	}
	if !strings.Contains(send(s.client, "DELETE", item, `{"revision":2}`, 409), `"current"`) {
		t.Fatal("no current summary")
	}
	send(s.client, "DELETE", item, `{"revision":3}`, 204)
	send(s.operator, "GET", item, "", 404)
}
