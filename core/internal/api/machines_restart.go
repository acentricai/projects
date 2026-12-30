package api

import (
	"crypto/sha256"
	"net/http"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func MachineRestart(db *store.DB, ms *machines.Service) Handlers {
	restart := func(w http.ResponseWriter, r *http.Request) {
		var body api.RestartMachine
		if err := decode(w, r, &body); err != nil {
			fail(w, r, err)
			return
		}
		if !body.Confirm {
			fail(w, r, problem.Invalid.Errorf("Confirm that running work will be interrupted"))
			return
		}
		req := store.Request{Actor: "owner", Operation: "machines.restart", Key: r.Header.Get(api.KeyHeader), Digest: sha256.Sum256([]byte(r.URL.EscapedPath()))}
		var state machines.Health
		err := db.Write(r.Context(), func(tx *store.Tx) error {
			previous, found, err := store.Replay(tx, req)
			if err != nil {
				return err
			}
			m := id.Machine(r.PathValue("machine"))
			if m == "" {
				p := id.Project(r.PathValue("project"))
				owner, err := team.Primary(tx, p, id.Member(r.PathValue("member")))
				if err != nil {
					return err
				}
				if owner.Archived {
					return problem.NotFound
				}
				m = owner.Machine
				assigned, err := ms.Project(tx, m)
				if err != nil {
					return err
				}
				if assigned != p {
					return problem.NotFound
				}
			}
			if found {
				if previous != string(m) {
					return problem.Conflict
				}
			} else {
				if err := ms.Restart(tx, m); err != nil {
					return err
				}
				if err := store.Save(tx, req, string(m)); err != nil {
					return err
				}
			}
			state, err = ms.Health(tx, m)
			return err
		})
		reply(w, r, api.MemberMachine{State: api.MachineState(state.State), Reason: state.Reason, Restartable: state.Restartable}, err)
	}
	return Handlers{"POST /v1/projects/{project}/members/{member}/machine/restart": restart, "POST /v1/machines/{machine}/restart": restart}
}
