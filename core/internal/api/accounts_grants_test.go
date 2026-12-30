package api

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/problem"
)

func TestDecodeGrants(t *testing.T) {
	read := func(grants string) (api.Grants, error) {
		var in api.CreateProject
		req := httptest.NewRequest("POST", "/v1/projects", strings.NewReader(`{"grants":`+grants+`}`))
		err := decode(httptest.NewRecorder(), req, &in)
		return in.Grants, err
	}
	for _, bad := range []string{`null`, `{"a":null}`, `{"a":{"m":null}}`, `{"":{"m":{}}}`, `{"a":{"":{}}}`, `{"a":{"m":{"unknown":true}}}`, `{"a":{"m":{"disable_persistent":true},"m":{}}}`} {
		if g, err := read(bad); !errors.Is(err, problem.Invalid) || len(g) > 0 {
			t.Errorf("%s: grants %v, error %v", bad, g, err)
		}
	}
	g, err := read(`{"a":{"m":{},"n":{"disable_persistent":true}},"b":{}}`)
	check(t, err)
	if _, ok := g["a"]["m"]; !ok || !g["a"]["n"].DisablePersistent || len(g["b"]) != 0 {
		t.Fatal("wrong grants", g)
	}
}
