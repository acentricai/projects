package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/problem"
)

func TestDropClient(t *testing.T) {
	var dropped []string
	var broken error
	drop := func(name string, err *error) func(context.Context, string) error {
		return func(_ context.Context, label string) error {
			dropped = append(dropped, name+" "+label)
			return *err
		}
	}
	routes := []api.Route{{Method: "DELETE", Path: "/v1/clients/{client}", For: api.Front}}
	s, err := build(routes, Clients(drop("a", &broken), drop("b", new(error))))
	check(t, err)
	client, _ := start(t, s)
	for range 2 {
		if got, _ := get(t, client, "DELETE", "/v1/clients/d-1"); got != 204 {
			t.Fatal(got)
		}
	}
	broken = problem.Busy.Errorf("busy")
	if got, _ := get(t, client, "DELETE", "/v1/clients/d-2"); got != 429 {
		t.Fatal("reported as done", got)
	}
	if want := []string{"a d-1", "b d-1", "a d-1", "b d-1", "a d-2", "b d-2"}; !slices.Equal(dropped, want) {
		t.Fatal(dropped)
	}
	for _, bad := range []string{"a%20b", "a%2Fb", strings.Repeat("a", 65)} {
		if got, _ := get(t, client, "DELETE", "/v1/clients/"+bad); got != 400 {
			t.Error(bad, got)
		}
	}
}

func TestClientLabel(t *testing.T) {
	for _, c := range []struct {
		sent []string
		want string
		ok   bool
	}{
		{nil, "", true}, {[]string{"d-A_9"}, "d-A_9", true},
		{[]string{""}, "", false}, {[]string{"a b"}, "", false}, {[]string{"a", "b"}, "", false}, {[]string{"é"}, "", false},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header[http.CanonicalHeaderKey(api.ClientHeader)] = c.sent
		if got, err := clientLabel(r); got != c.want || (err == nil) != c.ok {
			t.Error(c.sent, got, err)
		}
	}
}

// A planned route answers, and Core notices when its handler arrives.
func TestPlannedRoutes(t *testing.T) {
	routes := []api.Route{{Method: "GET", Path: "/v1/later", For: api.Browser}}
	later := notYet([]string{"GET /v1/later"})
	s, err := build(routes, later)
	check(t, err)
	client, _ := start(t, s)
	if got, e := get(t, client, "GET", "/v1/later"); got != 503 || e.Code != api.CodeUnavailable {
		t.Fatal(got, e)
	}
	real := Handlers{"GET /v1/later": func(http.ResponseWriter, *http.Request) {}}
	if _, err := build(routes, real, later); err == nil || !strings.Contains(err.Error(), "two handlers") {
		t.Fatal(err)
	}
}
