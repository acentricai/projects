package api

import (
	"errors"
	"net/http"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

func Templates(db *store.DB, log *events.Log, ms *machines.Service) Handlers {
	return Handlers{
		"GET /v1/projects/{project}/template": func(w http.ResponseWriter, r *http.Request) {
			var view machines.Template
			var head int64
			err := db.Read(r.Context(), func(tx *store.Tx) error {
				var err error
				view, err = ms.Template(tx, id.Project(r.PathValue("project")))
				if err != nil {
					return err
				}
				head, err = log.Head(tx)
				return err
			})
			if err != nil {
				fail(w, r, err)
				return
			}
			replyAt(w, r, head, api.ProjectTemplate(view))
		},
		"POST /v1/projects/{project}/template": func(w http.ResponseWriter, r *http.Request) {
			var in api.EditTemplate
			// Allow a 1 MiB draft even when every byte has a JSON escape.
			if err := decodeUpTo(w, r, &in, 6<<20+1024); err != nil {
				fail(w, r, err)
				return
			}
			var view machines.Template
			err := db.Write(r.Context(), func(tx *store.Tx) error {
				var err error
				view, err = ms.ChangeTemplate(tx, id.Project(r.PathValue("project")), machines.TemplateAction{Action: in.Action, Revision: in.Revision, Script: in.Script}, "owner", r.Header.Get(api.KeyHeader))
				return err
			})
			if errors.Is(err, problem.Conflict) && view.Revision != 0 {
				failStale(w, api.ProjectTemplate(view))
				return
			}
			reply(w, r, api.ProjectTemplate(view), err)
		},
	}
}
