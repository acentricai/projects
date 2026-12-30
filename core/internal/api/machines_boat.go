package api

import (
	"net/http"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/machines"
)

func Boat(ms *machines.Service) Handlers {
	view := func(a machines.BoatAccount) api.BoatAccount {
		return api.BoatAccount{Name: a.Name, State: a.State, Managed: a.Managed, Revision: a.Revision}
	}
	return Handlers{
		"GET /v1/boat": func(w http.ResponseWriter, r *http.Request) {
			a, err := ms.CheckBoat(r.Context())
			reply(w, r, view(a), err)
		},
		"PUT /v1/boat": func(w http.ResponseWriter, r *http.Request) {
			var req api.EditBoat
			if err := decode(w, r, &req); err != nil {
				fail(w, r, err)
				return
			}
			a, err := ms.ConnectBoat(r.Context(), req.Revision, req.Key)
			reply(w, r, view(a), err)
		},
	}
}
