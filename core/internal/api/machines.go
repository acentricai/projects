package api

import (
	"net/http"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/workflows"
)

func Machines(db *store.DB, ms *machines.Service) Handlers {
	return Handlers{"POST /v1/machines": func(w http.ResponseWriter, r *http.Request) {
		var req api.AttachMachine
		if err := decode(w, r, &req); err != nil {
			fail(w, r, err)
			return
		}
		var res api.AttachedMachine
		err := db.Write(r.Context(), func(tx *store.Tx) (err error) {
			res.ID, err = workflows.Attach(tx, ms, req.Host, r.Header.Get(api.KeyHeader))
			return err
		})
		reply(w, r, res, err)
	}}
}
