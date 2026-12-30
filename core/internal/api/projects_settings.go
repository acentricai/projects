package api

import (
	"net/http"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func editProject(db *store.DB, group *team.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in api.EditProject
		if err := decodeUpTo(w, r, &in, 1<<20); err != nil {
			fail(w, r, err)
			return
		}
		e := team.ProjectEdit{Name: in.Name, Timezone: in.Timezone}
		if in.Avatar != nil {
			avatar, err := team.NewAvatar(in.Avatar.Gradient, in.Avatar.Picture)
			if err != nil {
				fail(w, r, err)
				return
			}
			e.Avatar = &avatar
		}
		var out api.Project
		var saved bool
		err := db.Write(r.Context(), func(tx *store.Tx) error {
			p, ok, err := group.EditProject(tx, id.Project(r.PathValue("project")), in.Revision, e)
			if err != nil {
				return err
			}
			saved = ok
			out, err = projectView(tx, p)
			return err
		})
		if err == nil && !saved {
			failStale(w, out)
			return
		}
		reply(w, r, out, err)
	}
}

func machineDefaults(db *store.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var out api.MachineDefaults
		err := db.Read(r.Context(), func(tx *store.Tx) error {
			p, err := team.ProjectByID(tx, id.Project(r.PathValue("project")))
			if err != nil {
				return err
			}
			out.Revision = p.Revision
			out.Size, out.Script, err = team.Sandbox(tx, p.ID)
			return err
		})
		reply(w, r, out, err)
	}
}

func editMachineDefaults(db *store.DB, group *team.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in api.EditMachineDefaults
		// One byte of a script can occupy up to six bytes in JSON.
		if err := decodeUpTo(w, r, &in, 6<<20+1024); err != nil {
			fail(w, r, err)
			return
		}
		e := team.ProjectEdit{Size: in.Size, Script: in.Script}
		var out api.SavedMachineDefaults
		var saved bool
		err := db.Write(r.Context(), func(tx *store.Tx) error {
			p, ok, err := group.EditProject(tx, id.Project(r.PathValue("project")), in.Revision, e)
			out.Revision, saved = p.Revision, ok
			return err
		})
		if err == nil && !saved {
			failStale(w, out)
			return
		}
		reply(w, r, out, err)
	}
}
