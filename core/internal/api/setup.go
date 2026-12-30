package api

import (
	"net/http"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/github"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// Setup reads all facts in one transaction, so that they fit together.
func Setup(db *store.DB, log *events.Log, ac *accounts.Service, ms *machines.Service) Handlers {
	return Handlers{
		"GET /v1/setup": func(w http.ResponseWriter, r *http.Request) {
			var out api.Setup
			var head int64
			err := db.Read(r.Context(), func(tx *store.Tx) (err error) {
				if out.Accounts, err = ac.Connected(tx); err != nil {
					return err
				}
				if out.Boat, err = ms.Connected(tx); err != nil {
					return err
				}
				if out.GitHub, err = github.Connected(tx); err != nil {
					return err
				}
				owner, err := team.GetOwner(tx)
				if err != nil {
					return err
				}
				out.Owner = owner.Name != ""
				// The receipt outlives the project.
				first, _, err := store.Result(tx, "", "owner", "projects.create", "first-project")
				if err != nil {
					return err
				}
				out.FirstProject = id.Project(first)
				head, err = log.Head(tx)
				return err
			})
			if err != nil {
				fail(w, r, err)
				return
			}
			replyAt(w, r, head, out)
		},
	}
}
