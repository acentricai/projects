package api

import (
	"net/http"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
)

func ProjectDeletion(db *store.DB, group *team.Service, service workflows.Provisioning) Handlers {
	return Handlers{
		"DELETE /v1/projects/{project}": func(w http.ResponseWriter, r *http.Request) {
			var in api.DeleteProject
			if err := decode(w, r, &in); err != nil {
				fail(w, r, err)
				return
			}
			err := db.Write(r.Context(), func(tx *store.Tx) error {
				return service.DeleteProject(tx, group, id.Project(r.PathValue("project")), in.Name)
			})
			reply(w, r, nil, err)
		},
	}
}
