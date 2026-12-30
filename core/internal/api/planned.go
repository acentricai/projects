package api

import (
	"net/http"

	"github.com/acentricai/projects/core/internal/problem"
)

// planned lists routes whose types exist before their handlers, so that web pieces
// can use them. Whoever adds a handler removes the line here. Core does not start
// with both. The list must be empty before the first real installation.
var planned = []string{
	"GET /v1/hosts/{host}",
	"POST /v1/hosts/{host}/refresh",
	"GET /v1/personal-machines",
	"DELETE /v1/personal-machines/{machine}",
	"GET /v1/machine-links",
	"POST /v1/machine-links",
	"DELETE /v1/machine-links/{link}",
	"GET /v1/owner",
	"PATCH /v1/owner",
	"GET /v1/owner/avatar/{version}",
	"GET /v1/projects",
	"POST /v1/projects",
	"PATCH /v1/projects/{project}",
	"DELETE /v1/projects/{project}",
	"GET /v1/projects/{project}/avatar/{version}",
}

func notYet(patterns []string) Handlers {
	h := Handlers{}
	for _, p := range patterns {
		h[p] = func(w http.ResponseWriter, r *http.Request) {
			fail(w, r, problem.Unavailable.Errorf("this part of Core is not built yet"))
		}
	}
	return h
}
