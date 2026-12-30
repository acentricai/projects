package api

import (
	"net/http"

	"github.com/acentricai/projects/core/internal/problem"
)

// planned lists routes whose types exist before their handlers, so that web pieces
// can use them. Whoever adds a handler removes the line here. Core does not start
// with both. The list must be empty before the first real installation.
var planned = []string{
	"POST /v1/projects/{project}/members/{member}/machine/restart",
	"POST /v1/machines/{machine}/restart",
	"GET /v1/owner/avatar/{version}",
	"GET /v1/projects/{project}",
	"POST /v1/projects/{project}/provision",
	"GET /v1/projects/{project}/machines",
	"PATCH /v1/projects/{project}/machines",
	"GET /v1/projects/{project}/grants",
	"PUT /v1/projects/{project}/accounts/{account}",
	"PATCH /v1/projects/{project}",
	"DELETE /v1/projects/{project}",
	"GET /v1/projects/{project}/avatar/{version}",
	"GET /v1/projects/{project}/members",
	"POST /v1/projects/{project}/members",
	"GET /v1/projects/{project}/members/{member}/transcript/export",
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
