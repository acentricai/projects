package api

import (
	"crypto/rand"
	"errors"
	"net/http"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/workflows"
)

// Until the settings screen moves to /places it edits the first account.
func Boat(s workflows.Places) Handlers {
	view := func(a places.Entry) api.BoatAccount {
		return api.BoatAccount{Name: a.Owner, State: a.State, Managed: a.Managed, Revision: a.Revision}
	}
	empty := rand.Text()
	get := func(r *http.Request) (c places.Connection, err error) {
		err = s.DB.Read(r.Context(), func(tx *store.Tx) error {
			p, err := s.Registry.First(tx)
			if errors.Is(err, problem.NotFound) {
				c = places.Connection{Entry: places.Entry{Provider: s.Registry.Provider, Name: s.Registry.Name, State: "disconnected", Revision: empty}}
				return nil
			}
			if err != nil {
				return err
			}
			c, err = s.Registry.Get(tx, p)
			return err
		})
		return c, err
	}
	return Handlers{
		"GET /v1/boat": func(w http.ResponseWriter, r *http.Request) {
			c, err := get(r)
			if err != nil {
				fail(w, r, err)
				return
			}
			reply(w, r, view(c.Inspect(r.Context())), nil)
		},
		"PUT /v1/boat": func(w http.ResponseWriter, r *http.Request) {
			var req api.EditBoat
			if err := decode(w, r, &req); err != nil {
				fail(w, r, err)
				return
			}
			c, err := get(r)
			if err != nil {
				fail(w, r, err)
				return
			}
			if req.Revision != c.Revision {
				fail(w, r, problem.Conflict)
				return
			}
			if c.ID != "" {
				p, err := s.Edit(r.Context(), c.ID, c.Revision, nil, &req.Key)
				reply(w, r, view(p.Entry), err)
				return
			}
			change, err := s.Registry.Prepare(r.Context(), c, nil, &req.Key)
			if err != nil {
				fail(w, r, err)
				return
			}
			var e places.Entry
			err = s.DB.Write(r.Context(), func(tx *store.Tx) error {
				if _, err := s.Registry.First(tx); !errors.Is(err, problem.NotFound) {
					if err != nil {
						return err
					}
					return problem.Conflict
				}
				e, err = s.Registry.Apply(tx, change)
				if err != nil {
					return err
				}
				if err := s.Backfill(tx); err != nil {
					return err
				}
				return s.Log.Touch(tx, "machine", string(e.ID))
			})
			reply(w, r, view(e), err)
		},
	}
}
