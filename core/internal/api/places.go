package api

import (
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"net/http"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/workflows"
)

func placeView(p workflows.Place) api.Place {
	return api.Place{
		ID: p.ID, Name: p.Name, Provider: p.Provider, Kind: api.PlaceKind(p.Kind),
		Owner: p.Owner, State: api.PlaceState(p.State), Managed: p.Managed, Revision: p.Revision,
		Sizes: p.Sizes, Machine: p.Machine, Machines: p.Machines, Projects: p.Projects,
	}
}

func Places(service workflows.Places) Handlers {
	return Handlers{
		"GET /v1/places": func(w http.ResponseWriter, r *http.Request) {
			list, err := service.List(r.Context())
			var out []api.Place
			for _, p := range list {
				out = append(out, placeView(p))
			}
			reply(w, r, out, err)
		},
		"POST /v1/places": func(w http.ResponseWriter, r *http.Request) {
			var in api.ConnectPlace
			if err := decode(w, r, &in); err != nil {
				fail(w, r, err)
				return
			}
			raw, err := json.Marshal(in)
			if err != nil {
				fail(w, r, err)
				return
			}
			req := store.Request{Actor: "owner", Operation: "places/connect", Key: r.Header.Get(api.KeyHeader), Digest: sha256.Sum256(raw)}
			p, err := service.Connect(r.Context(), req, in.Provider, in.Name, in.Key)
			reply(w, r, placeView(p), err)
		},
		"PATCH /v1/places/{place}": func(w http.ResponseWriter, r *http.Request) {
			place, err := id.Parse[id.Place](r.PathValue("place"))
			if err != nil {
				fail(w, r, err)
				return
			}
			var in api.EditPlace
			if err := decode(w, r, &in); err != nil {
				fail(w, r, err)
				return
			}
			p, err := service.Edit(r.Context(), place, in.Revision, in.Name, in.Key)
			if errors.Is(err, problem.Conflict) && p.ID != "" {
				failStale(w, placeView(p))
				return
			}
			reply(w, r, placeView(p), err)
		},
		"DELETE /v1/places/{place}": func(w http.ResponseWriter, r *http.Request) {
			place, err := id.Parse[id.Place](r.PathValue("place"))
			if err == nil {
				err = service.Remove(r.Context(), place)
			}
			reply(w, r, nil, err)
		},
	}
}
