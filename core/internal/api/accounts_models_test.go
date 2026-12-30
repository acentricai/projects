package api

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
)

type modelProbe struct {
	provider.Provider
	profile provider.Profile
	during  func()
}

func (p *modelProbe) Close() error { return nil }
func (p *modelProbe) Account(context.Context) (provider.Account, error) {
	return provider.Account{ID: p.profile.AccountID, Provider: "test"}, nil
}
func (p *modelProbe) Models(context.Context) (provider.Catalog, error) {
	p.during()
	return provider.Catalog{
		{ID: "main", Capabilities: provider.ModelCapabilities{Reasoning: provider.ReasoningCapabilities{Default: "high", Levels: []provider.Reasoning{"low", "high"}}, Persistent: provider.PersistentCapabilities{Supported: new(true)}}},
		{ID: "other"},
	}, nil
}

func TestProjectModelAccess(t *testing.T) {
	db := storetest.Open(t, events.Schema, accounts.Schema, team.Schema)
	log := events.New()
	p := new(modelProbe)
	ac := accounts.New(db, log, map[string]accounts.Factory{"test": func(_ context.Context, profile provider.Profile) (provider.Provider, error) {
		p.profile = profile
		return p, nil
	}})
	defer ac.Close()
	ctx := t.Context()
	a, err := ac.Register(ctx, "test", "Visible", storetest.Dir(t))
	check(t, err)
	_, err = ac.Register(ctx, "test", "Hidden", storetest.Dir(t))
	check(t, err)
	all := accounts.Grants{a.ID: {"main": {}, "other": {}}}
	limited := accounts.Grants{a.ID: {"main": {DisabledReasoning: []provider.Reasoning{"high"}, DisablePersistent: true}}}
	people := team.New(log)
	var manager team.Subject
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		var err error
		manager, err = people.CreateProject(tx, team.NewProject{Name: "One", Grants: all, Manager: team.NewMember{Machine: id.New[id.Machine](), Choice: accounts.Choice{Account: a.ID, Model: "main"}, Cwd: "~/repo"}})
		return err
	}))
	change := func(g accounts.Grants) {
		if err := db.Write(ctx, func(tx *store.Tx) error { return people.SetGrants(tx, manager.Project, g) }); err != nil {
			t.Error(err)
		}
	}
	mux := http.NewServeMux()
	for pattern, h := range AccountModels(db, log, ac) {
		mux.HandleFunc(pattern, h)
	}
	get := func(path string, status int, result any) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != status {
			t.Fatalf("%s: %d want %d", path, w.Code, status)
		}
		if result != nil {
			check(t, json.Unmarshal(w.Body.Bytes(), result))
		}
	}
	path := "/v1/projects/" + string(manager.Project) + "/accounts"
	var as []api.Account
	get(path, 200, &as)
	if len(as) != 1 || as[0].ID != a.ID || as[0].Name != "Visible" {
		t.Fatal("wrong project accounts", as)
	}
	path += "/" + string(a.ID) + "/models"
	p.during = func() { change(limited) }
	var rows []api.Model
	get(path, 200, &rows)
	if len(rows) != 1 || rows[0].Reasoning == nil || !slices.Equal(*rows[0].Reasoning, []string{"low"}) || !rows[0].RequiresReasoning || rows[0].Persistent == nil || *rows[0].Persistent {
		t.Fatal("did not recheck after discovery", rows)
	}
	change(all)
	p.during = func() { t.Error("unexpected live read") }
	get(path, 200, &rows)
	if len(rows) != 2 || rows[1].Reasoning != nil || len(*rows[0].Reasoning) != 2 {
		t.Fatal("stale grants or lost unknown controls", rows)
	}
	p.during = func() { change(nil) }
	get(path+"/main", 409, nil)
	p.during = func() { t.Error("ungranted read") }
	get(path, 403, nil)
	get(path+"/main", 403, nil)
}
