package api

import (
	"errors"
	"net/http"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func Owner(db *store.DB, group *team.Service) Handlers {
	return Handlers{
		"GET /v1/owner": func(w http.ResponseWriter, r *http.Request) {
			var p team.Profile
			err := db.Read(r.Context(), func(tx *store.Tx) (err error) { p, err = team.GetOwner(tx); return err })
			reply(w, r, ownerView(p), err)
		},
		"PATCH /v1/owner": func(w http.ResponseWriter, r *http.Request) {
			var in api.EditOwner
			if err := decode(w, r, &in); err != nil {
				fail(w, r, err)
				return
			}
			if in.Avatar != nil {
				fail(w, r, problem.Invalid.Errorf("the avatar cannot be changed yet"))
				return
			}
			var p team.Profile
			err := db.Write(r.Context(), func(tx *store.Tx) (err error) {
				p, err = group.EditOwner(tx, team.EditProfile{Revision: in.Revision, Name: in.Name, Timezone: in.Timezone})
				return err
			})
			if errors.Is(err, team.ErrStale) {
				failStale(w, ownerView(p))
				return
			}
			reply(w, r, ownerView(p), err)
		},
	}
}

func ownerView(p team.Profile) api.Owner {
	return api.Owner{Name: p.Name, Timezone: p.Timezone, Revision: p.Revision, Avatar: api.Avatar{Gradient: new(0)}}
}
