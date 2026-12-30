package api

import (
	"errors"
	"net/http"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

func machineView(st machines.Status) api.MachineStatus {
	out := api.MachineStatus{ID: st.ID, State: string(st.State), Created: st.Created, Provider: "existing", Environment: st.Environment, Host: st.Host, Ready: st.Ready, Online: st.Online, Active: st.Active, PowerProblem: st.PowerProblem, Size: st.Size, Version: st.Version, Problem: st.Problem}
	if st.Size != "" {
		out.Provider = "boat"
	}
	if q := st.Setup; q.Attempt != 0 {
		out.Setup = &api.MachineSetup{State: q.State, Attempt: q.Attempt, Command: q.Command, ExitCode: q.ExitCode, Reason: q.Reason}
	}
	return out
}

// MachineLifecycle serves the operator socket only. POST /v1/machines
// attaches an enrolled Host; new sandboxes come from project workflows.
func MachineLifecycle(db *store.DB, ms *machines.Service) Handlers {
	const base = "/v1/machines/{machine}"
	machine := func(r *http.Request) id.Machine { return id.Machine(r.PathValue("machine")) }
	status := func(w http.ResponseWriter, r *http.Request) {
		st, err := ms.Status(r.Context(), machine(r))
		reply(w, r, machineView(st), err)
	}
	return Handlers{
		"GET /v1/machines": func(w http.ResponseWriter, r *http.Request) {
			all, err := ms.List(r.Context())
			out := make([]api.MachineStatus, len(all))
			for i, st := range all {
				out[i] = machineView(st)
			}
			reply(w, r, out, err)
		},
		"GET " + base: status,
		"DELETE " + base: func(w http.ResponseWriter, r *http.Request) {
			m := machine(r)
			err := db.Write(r.Context(), func(tx *store.Tx) error {
				project, err := ms.Project(tx, m)
				if errors.Is(err, problem.NotFound) {
					return nil
				}
				if err != nil {
					return err
				}
				if project != "" {
					return problem.Conflict.Errorf("Machine belongs to a project")
				}
				return ms.Remove(tx, m)
			})
			reply(w, r, nil, err)
		},
	}
}
