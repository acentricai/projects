package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

func resourceServer(t *testing.T) (*Server, string) {
	t.Helper()
	ctx := t.Context()
	db := storetest.Open(t, events.Schema, accounts.Schema, team.Schema, resources.Schema)
	log := events.New()
	ac := accounts.New(db, log, map[string]accounts.Factory{"test": func(context.Context, provider.Profile) (provider.Provider, error) { return scripted.New(nil), nil }})
	t.Cleanup(func() { ac.Close() })
	acct, err := ac.Register(ctx, "test", "Test", storetest.Dir(t))
	check(t, err)
	group := team.New(log)
	var project id.Project
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		m := team.NewMember{Choice: accounts.Choice{Account: acct.ID, Model: "model"}, Machine: id.New[id.Machine]()}
		root, err := group.CreateProject(tx, team.NewProject{Name: "One", Grants: accounts.Grants{acct.ID: {"model": {}}}, Manager: m})
		project = root.Project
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
	return s, "/v1/projects/" + string(project) + "/resources"
}

func TestResourceSettings(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-bearer" {
			http.Error(w, "fixture-bearer", 401)
			return
		}
		switch r.URL.Path {
		case "/tools":
			io.WriteString(w, `{"tools":[{"name":"copy","summary":"Copy data","stdin":true}]}`)
		default:
			t.Error("unexpected request")
		}
	}))
	defer server.Close()
	s, base := resourceServer(t)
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
	send(s.Gateway, "POST", base, fmt.Sprintf(`{"name":"docs","url":%q}`, server.URL), 422)
	create := fmt.Sprintf(`{"name":"docs","url":%q,"bearer_token":"fixture-bearer"}`, server.URL)
	var row api.Resource
	check(t, json.Unmarshal([]byte(send(s.Gateway, "POST", base, create, 200)), &row))
	if row.Revision != 1 || !row.HasBearerToken || row.ToolCount != 1 {
		t.Fatal("wrong registration")
	}
	item := base + "/" + string(row.ID)
	page := send(s.Gateway, "GET", base, "", 200)
	if !strings.Contains(page, `"ready":true`) || strings.Contains(page, `"manager"`) || strings.Contains(page, "Copy data") {
		t.Fatal("bad settings summary")
	}
	send(s.Gateway, "GET", item, "", 404)
	var detail api.ResourceDetail
	check(t, json.Unmarshal([]byte(send(s.Operator, "GET", item, "", 200)), &detail))
	if detail.ManagedBy != "human" || len(detail.Tools) != 1 || len(detail.Members) != 0 || detail.PendingRevocations != 0 {
		t.Fatal("wrong detail")
	}
	send(s.Gateway, "POST", item+"/refresh", `{"revision":1}`, 200)
	server.Close()
	send(s.Gateway, "PATCH", item, `{"revision":2,"description":"offline"}`, 200)
	send(s.Gateway, "GET", item+"/tools", "", 400)
	send(s.Gateway, "GET", item+"/tools?revision=2", "", 409)
	if !strings.Contains(send(s.Gateway, "GET", item+"/tools?revision=3", "", 200), "Copy data") {
		t.Fatal("missing cached tools")
	}
	if !strings.Contains(send(s.Gateway, "DELETE", item, `{"revision":2}`, 409), `"current"`) {
		t.Fatal("no current summary")
	}
	send(s.Gateway, "DELETE", item, `{"revision":3}`, 204)
	send(s.Operator, "GET", item, "", 404)
}
