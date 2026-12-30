package api

import (
	"net/http"

	"github.com/acentricai/projects/core/api"
)

// Status answers with the given facts, which do not change while Core runs.
func Status(st api.Status) Handlers {
	return Handlers{
		"GET /v1/status": func(w http.ResponseWriter, r *http.Request) { reply(w, r, st, nil) },
	}
}
