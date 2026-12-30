package api

import (
	"net/http"

	"github.com/acentricai/projects/core/internal/problem"
)

// planned lists routes whose types exist before their handlers, so that web pieces
// can use them. Whoever adds a handler removes the line here. Core does not start
// with both. The list must be empty before the first real installation.
var planned = []string{
	"GET /v1/projects/{project}/resources",
	"POST /v1/projects/{project}/resources",
	"PATCH /v1/projects/{project}/resources/{resource}",
	"DELETE /v1/projects/{project}/resources/{resource}",
	"POST /v1/projects/{project}/resources/{resource}/refresh",
	"GET /v1/projects/{project}/resources/{resource}/tools",
	"GET /v1/projects/{project}/resources/{resource}",
	"PUT /v1/projects/{project}/resources/{resource}/manager",
	"POST /v1/projects/{project}/resources/{resource}/call",
	"GET /v1/projects/{project}/members/{member}/resources",
	"PUT /v1/projects/{project}/members/{member}/resources/{resource}",
	"DELETE /v1/projects/{project}/members/{member}/resources/{resource}",
	"GET /v1/projects/{project}/template",
	"POST /v1/projects/{project}/template",
	"DELETE /v1/accounts/{account}",
	"GET /v1/accounts/{account}/limits",
	"POST /v1/accounts/{account}/limits/preview",
	"GET /v1/accounts/{account}/usage",
	"GET /v1/accounts/{account}/sessions/{session}/usage",
	"GET /v1/members/{member}/usage",
	"GET /v1/owner",
	"PATCH /v1/owner",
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
	"PUT /v1/projects/{project}/members/{member}/read",
	"POST /v1/projects/{project}/attachments",
	"GET /v1/projects/{project}/attachments/{attachment}",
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
