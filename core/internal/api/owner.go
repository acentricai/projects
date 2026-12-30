package api

import (
	"errors"
	"net/http"

	"github.com/acentricai/projects/core/api"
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
		"GET /v1/owner/avatar/{version}": func(w http.ResponseWriter, r *http.Request) {
			var data []byte
			err := db.Read(r.Context(), func(tx *store.Tx) (err error) {
				data, err = team.OwnerPicture(tx, r.PathValue("version"))
				return err
			})
			picture(w, r, data, err)
		},
		"PATCH /v1/owner": func(w http.ResponseWriter, r *http.Request) {
			var in api.EditOwner
			if err := decodeUpTo(w, r, &in, 1<<20); err != nil {
				fail(w, r, err)
				return
			}
			edit := team.EditProfile{Revision: in.Revision, Name: in.Name, Timezone: in.Timezone}
			if in.Avatar != nil {
				a, err := team.NewAvatar(in.Avatar.Gradient, in.Avatar.Picture)
				if err != nil {
					fail(w, r, err)
					return
				}
				edit.Avatar = &a
			}
			var p team.Profile
			err := db.Write(r.Context(), func(tx *store.Tx) (err error) {
				p, err = group.EditOwner(tx, edit)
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
	out := api.Owner{Name: p.Name, Timezone: p.Timezone, Revision: p.Revision}
	if p.Avatar == "" {
		out.Avatar.Gradient = &p.Gradient
	} else {
		out.Avatar.Picture = "/v1/owner/avatar/" + p.Avatar
	}
	return out
}
