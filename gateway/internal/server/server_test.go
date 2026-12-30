package server

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/acentricai/projects/core/api"
)

func TestOnlyBrowserRoutes(t *testing.T) {
	dir, err := os.MkdirTemp("", "gateway")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "client.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	core := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, r.URL, r.Header.Get("Cookie"), r.Header.Get("X-Forwarded-For"), r.Header.Get(api.KeyHeader))
	}))
	core.Listener = ln
	core.Start()
	defer core.Close()

	h := build(path, []api.Route{
		{Method: "GET", Path: "/v1/open/{id}", For: api.Browser},
		{Method: "GET", Path: "/v1/front", For: api.Front},
		{Method: "GET", Path: "/v1/operator", For: api.Operator},
		{Method: "GET", Path: "/v1/open/front", For: api.Front},
		{Method: "GET", Path: "/v1/open/operator", For: api.Operator},
	})
	for target, want := range map[string]int{
		"GET /v1/open/a?x=1": 200, "POST /v1/open/a": 405, "GET /v1/front": 404, "GET /v1/operator": 404,
		"GET /v1/open/front": 404, "GET /v1/open/operator": 404, "GET /v1/open/%66ront": 404, "HEAD /v1/open/front": 404,
		"GET /v1/other": 404, "GET /v1/open/../operator": 307, "GET /v1/open/..%2foperator": 200, "GET //v1/operator": 307,
	} {
		var method, url string
		fmt.Sscan(target, &method, &url)
		r := httptest.NewRequest(method, url, nil)
		r.Header.Set("Cookie", "secret")
		r.Header.Set("X-Forwarded-For", "1.2.3.4")
		r.Header.Set(api.KeyHeader, "|key")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s: %d", target, w.Code)
		}
		if target == "GET /v1/open/a?x=1" && w.Body.String() != "/v1/open/a?x=1|key" {
			t.Errorf("Core received %q", w.Body)
		}
		// An encoded slash stays part of the parameter.
		if target == "GET /v1/open/..%2foperator" && w.Body.String() != "/v1/open/..%2foperator|key" {
			t.Errorf("Core received %q", w.Body)
		}
	}
}
