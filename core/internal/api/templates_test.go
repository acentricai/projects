package api

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
)

func TestTemplatePlace(t *testing.T) {
	db := storetest.Open(t, events.Schema, places.Schema, machines.Schema)
	log := events.New()
	ms := machines.New(db, log, nil, placestest.Config())
	a, b := id.New[id.Place](), id.New[id.Place]()
	check(t, db.Write(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO places(id,provider,name) VALUES(?,'test','One'),(?,'test','Two')`, a, b)
		return err
	}))
	handlers := machines.TemplateHandlers{
		Project: func(*store.Tx, id.Project, id.Place) (string, string, error) { return "small", "", nil },
	}
	check(t, ms.Start(t.Context(), machines.Handlers{Templates: handlers}))
	defer ms.Close()
	mux := http.NewServeMux()
	for pattern, handler := range Templates(db, log, ms) {
		mux.HandleFunc(pattern, handler)
	}
	path := "/v1/projects/" + string(id.New[id.Project]()) + "/template"
	request := func(method, query string, status int) api.ProjectTemplate {
		t.Helper()
		var body string
		if method == "POST" {
			body = `{"revision":1,"action":"update","script":"echo second"}`
		}
		r := httptest.NewRequestWithContext(t.Context(), method, path+query, strings.NewReader(body))
		r.Header.Set(api.KeyHeader, "edit")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: got %d, want %d", method, query, w.Code, status)
		}
		var view api.ProjectTemplate
		if status == 200 {
			check(t, json.Unmarshal(w.Body.Bytes(), &view))
		}
		return view
	}
	second := "?place=" + string(b)
	v := request("POST", second, 200)
	if v.Script != "echo second" || request("POST", second, 200) != v || request("GET", second, 200) != v {
		t.Fatal("wrong draft or replay")
	}
	request("POST", "?place="+string(a), 409)
	request("POST", "", 409)
	if request("GET", "", 200).Script != "" {
		t.Fatal("editing second place changed the default draft")
	}
	for _, query := range []string{"?place=", "?place=invalid", second + "&place=" + string(a)} {
		request("POST", query, 400)
	}
}
