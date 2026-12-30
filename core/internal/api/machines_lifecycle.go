package api

import (
	"crypto/sha256"
	"encoding/json/v2"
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
		out.Capabilities = append(out.Capabilities, "delete_environment", "auto_wake")
		if st.State == machines.Attached {
			out.Capabilities = append(out.Capabilities, "restart")
		}
	}
	if st.State == machines.Attached && (st.Ready || st.Problem == "") {
		out.Capabilities = append(out.Capabilities, "commands", "files", "terminals", "ports")
		if st.Networked {
			out.Capabilities = append(out.Capabilities, "network")
		}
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
	prepare := func(w http.ResponseWriter, r *http.Request) {
		m := machine(r)
		var retry *api.RetryMachineSetup
		operation := "machines.provision"
		if r.Pattern == "POST "+base+"/setup/retry" {
			operation = "machines.retry"
			retry = new(api.RetryMachineSetup)
			if err := decode(w, r, retry); err != nil {
				fail(w, r, err)
				return
			}
		}
		body, err := json.Marshal([]any{m, retry})
		if err != nil {
			fail(w, r, err)
			return
		}
		request := store.Request{Actor: "owner", Operation: operation, Key: r.Header.Get(api.KeyHeader), Digest: sha256.Sum256(body)}
		err = db.Write(r.Context(), func(tx *store.Tx) error {
			if _, found, err := store.Replay(tx, request); err != nil || found {
				return err
			}
			if err := ms.OperatorPrepare(tx, m); err != nil {
				return err
			}
			var err error
			if retry == nil {
				err = ms.Provision(tx, m)
			} else {
				err = ms.RetrySetup(tx, m, retry.Attempt, retry.UseProjectSetup)
			}
			if err != nil {
				return err
			}
			return store.Save(tx, request, string(m))
		})
		if err != nil {
			fail(w, r, err)
			return
		}
		status(w, r)
	}
	network := func(w http.ResponseWriter, r *http.Request) {
		m := machine(r)
		var n machines.Network
		var err error
		if r.Method == http.MethodPut {
			var q api.JoinMachineNetwork
			if err := decode(w, r, &q); err != nil {
				fail(w, r, err)
				return
			}
			err = db.Write(r.Context(), func(tx *store.Tx) error { var err error; n, err = ms.JoinNetwork(tx, m, q.ID); return err })
		} else {
			err = db.Read(r.Context(), func(tx *store.Tx) error { var err error; n, err = ms.Network(tx, m); return err })
		}
		reply(w, r, api.MachineNetwork{ID: n.ID, Hostname: n.Hostname}, err)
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
		"GET " + base:                   status,
		"POST " + base + "/provision":   prepare,
		"POST " + base + "/setup/retry": prepare,
		"GET " + base + "/network":      network,
		"PUT " + base + "/network":      network,
		"GET " + base + "/power": func(w http.ResponseWriter, r *http.Request) {
			p, err := ms.PowerStatus(r.Context(), machine(r))
			reply(w, r, api.MachinePower{State: p.State, SleepAt: p.SleepAt, ExpiresAt: p.ExpiresAt}, err)
		},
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
