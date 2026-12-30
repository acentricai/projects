package api

import (
	"net/http"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/workflows"
)

func ProjectDeletion(service workflows.Members) Handlers {
	return Handlers{
		"DELETE /v1/projects/{project}": func(w http.ResponseWriter, r *http.Request) {
			var in api.DeleteProject
			if err := decode(w, r, &in); err != nil {
				fail(w, r, err)
				return
			}
			err := service.DeleteProject(r.Context(), id.Project(r.PathValue("project")), in.Name)
			reply(w, r, nil, err)
		},
	}
}
