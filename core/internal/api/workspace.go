package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// machineLimit covers waking the Machine. The web client waits 90 seconds.
const machineLimit = 80 * time.Second

// ManagerMachine returns the Machine of a project's Manager and the directory in
// which it works. Whoever changes the answer also marks something as changed.
type ManagerMachine func(tx *store.Tx, p id.Project) (m id.Machine, cwd string, err error)

type workspace struct {
	db       *store.DB
	log      *events.Log
	machines *machines.Service
	manager  ManagerMachine
}

// Workspace serves the terminals, ports and previews of a Manager's Machine.
func Workspace(db *store.DB, log *events.Log, m *machines.Service, manager ManagerMachine) Handlers {
	ws := &workspace{db, log, m, manager}
	return Handlers{
		"GET /v1/projects/{project}/manager/ports":                   ws.ports,
		"GET /v1/projects/{project}/manager/terminals":               ws.terminals,
		"DELETE /v1/projects/{project}/manager/terminals/{terminal}": ws.closeTerminal,
		"GET /v1/projects/{project}/manager/terminal":                ws.terminal,
		"POST /v1/projects/{project}/manager/previews":               ws.checkPreview,
		"GET /v1/projects/{project}/manager/previews/{port}":         ws.connectPreview,
	}
}

var errReassigned = problem.Conflict.Errorf("the Manager has another Machine now")

// access is the use of a Manager's Machine by one request.
type access struct {
	machines.Lease
	ID  id.Machine
	Cwd string
	// Ends with the request, and with errReassigned as its cause when the Manager
	// loses this Machine. Whatever is open on the Machine must end with it.
	Context context.Context
}

// use calls f with the Manager's Machine, which cannot be removed meanwhile. If
// want is set, it must be that Machine.
func (ws *workspace) use(r *http.Request, want id.Machine, f func(access) error) error {
	project, err := id.Parse[id.Project](r.PathValue("project"))
	if err != nil {
		return err
	}
	assigned := func() (m id.Machine, cwd string, err error) {
		err = ws.db.Read(r.Context(), func(tx *store.Tx) error { m, cwd, err = ws.manager(tx, project); return err })
		return m, cwd, err
	}
	next := ws.log.Next() // Before reading, so that no change falls in between.
	machine, cwd, err := assigned()
	if err != nil {
		return err
	}
	if want != "" && want != machine {
		return errReassigned
	}
	ctx, cancel := context.WithCancelCause(r.Context())
	defer cancel(nil)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-next:
			}
			next = ws.log.Next()
			// Also if the project is gone or the answer is not known.
			if m, _, err := assigned(); err != nil || m != machine {
				cancel(errReassigned)
				return
			}
		}
	}()
	limited, stop := context.WithTimeout(ctx, machineLimit)
	lease, err := ws.machines.Acquire(limited, machine)
	stop()
	if err == nil {
		defer lease.Release()
		err = f(access{Lease: lease, ID: machine, Cwd: cwd, Context: ctx})
	}
	if err != nil && errors.Is(context.Cause(ctx), errReassigned) {
		return errReassigned
	}
	return err
}

// ports lists every port once, although a program may listen on several addresses.
func (ws *workspace) ports(w http.ResponseWriter, r *http.Request) {
	out := []api.Port{}
	err := ws.use(r, "", func(a access) error {
		ctx, cancel := context.WithTimeout(a.Context, machineLimit)
		defer cancel()
		list, err := a.Machine.ListPorts(ctx)
		at := map[uint16]int{}
		for _, p := range list {
			i, known := at[p.Number]
			switch {
			case p.Number == 0:
			case !known:
				at[p.Number] = len(out)
				out = append(out, api.Port{Port: p.Number, Process: p.Process})
			case out[i].Process == "":
				out[i].Process = p.Process
			}
		}
		return err
	})
	reply(w, r, out, err)
}
