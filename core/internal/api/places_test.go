package api

import (
	"bytes"
	"encoding/json/v2"
	"net/http/httptest"
	"testing"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
)

func TestPlaces(t *testing.T) {
	db := storetest.Open(t, events.Schema, accounts.Schema, hosts.Schema, places.Schema, machines.Schema, team.Schema)
	log, registry := events.New(), placestest.Config()
	links, err := hosts.New(db, storetest.Dir(t))
	check(t, err)
	ms := machines.New(db, log, links, registry)
	handlers := Places(workflows.Places{DB: db, Log: log, Registry: registry, Machines: ms, Hosts: links})
	var routes []api.Route
	for _, r := range api.Routes {
		if handlers[r.Pattern()] != nil {
			routes = append(routes, r)
		}
	}
	server, err := build(routes, handlers)
	check(t, err)
	const secret = "private-test-value"
	call := func(method, path, key string, in any, status int, out any) {
		t.Helper()
		var data []byte
		if in != nil {
			data, err = json.Marshal(in)
			check(t, err)
		}
		r := httptest.NewRequestWithContext(t.Context(), method, "/v1/places"+path, bytes.NewReader(data))
		r.Header.Set(api.KeyHeader, key)
		w := httptest.NewRecorder()
		server.Gateway.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s places%s: got %d, want %d", method, path, w.Code, status)
		}
		if bytes.Contains(w.Body.Bytes(), []byte(secret)) || bytes.Contains(w.Body.Bytes(), []byte(`"key"`)) {
			t.Fatal("place response exposed a credential")
		}
		if out != nil {
			check(t, json.Unmarshal(w.Body.Bytes(), out))
		}
	}

	in := api.ConnectPlace{Provider: "test", Name: "First", Key: secret}
	var p, replay api.Place
	call("POST", "", "", in, 400, nil)
	call("POST", "", "connect", in, 200, &p)
	call("POST", "", "connect", in, 200, &replay)
	if p.ID == "" || replay.ID != p.ID || p.State != api.PlaceConnected || p.Kind != api.PlaceSandbox || p.Revision == "" {
		t.Fatal("unexpected connection or replay")
	}
	in.Name = "Second"
	call("POST", "", "connect", in, 409, nil)
	call("POST", "", "duplicate", in, 409, nil)

	path := "/" + string(p.ID)
	edit := api.EditPlace{Revision: p.Revision, Name: &in.Name}
	var renamed api.Place
	call("PATCH", path, "", edit, 200, &renamed)
	var stale struct {
		Current api.Place `json:"current"`
	}
	call("PATCH", path, "", edit, 409, &stale)
	if renamed.Name != in.Name || renamed.Revision == p.Revision || stale.Current.Revision != renamed.Revision {
		t.Fatal("stale edit did not return the current place")
	}
	var list []api.Place
	call("GET", "", "", nil, 200, &list)
	if len(list) != 1 || list[0].ID != p.ID || list[0].Name != renamed.Name {
		t.Fatal("expected only the renamed place")
	}
	call("DELETE", path, "", nil, 204, nil)
	call("GET", "", "", nil, 200, &list)
	if len(list) != 0 {
		t.Fatal("place still present after removal")
	}
}
