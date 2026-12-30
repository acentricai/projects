package api

import (
	"net/http"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func memberMachine(h machines.Health) api.MemberMachine {
	return api.MemberMachine{State: api.MachineState(h.State), Reason: h.Reason, Restartable: h.Restartable, Since: h.Since, Idle: h.Idle}
}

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
		var state machines.Health
		err := db.Write(r.Context(), func(tx *store.Tx) error {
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
			if err := ms.Restart(tx, m, r.Header.Get(api.KeyHeader)); err != nil {
				return err
			}
			var err error
			state, err = ms.Health(tx, m)
			return err
		})
		reply(w, r, memberMachine(state), err)
	}
	return Handlers{"POST /v1/projects/{project}/members/{member}/machine/restart": restart, "POST /v1/machines/{machine}/restart": restart}
}
