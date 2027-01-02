package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/internal/link"
)

// machineLimit covers waking the Machine. The web client waits 90 seconds.
const machineLimit = 80 * time.Second

// FindMember returns the first agent of a member of the project, with the Machine and
// the directory in which it works. Whoever changes these, or deletes the member, also
// marks something as changed.
type FindMember func(*store.Tx, id.Project, id.Member) (team.Subject, error)

type workspace struct {
	db       *store.DB
	log      *events.Log
	machines *machines.Service
	find     FindMember
}

// Workspace serves the terminals, ports and previews of the members' Machines.
func Workspace(db *store.DB, log *events.Log, m *machines.Service, find FindMember) Handlers {
	ws := &workspace{db, log, m, find}
	return Handlers{
		"GET " + memberPath + "/ports":                   ws.ports,
		"GET " + memberPath + "/terminals":               ws.terminals,
		"DELETE " + memberPath + "/terminals/{terminal}": ws.closeTerminal,
		"GET " + memberPath + "/terminal":                ws.terminal,
		"POST " + memberPath + "/previews":               ws.checkPreview,
		"GET " + memberPath + "/previews/{port}":         ws.connectPreview,
	}
}

var errReassigned = problem.Conflict.Errorf("the member has another Machine now")

// access is the use of a member's Machine by one request.
type access struct {
	machines.Lease
	ID  id.Machine
	Cwd string
	// Ends with the request, and with errReassigned as its cause when the member
	// loses this Machine. Whatever is open on the Machine must end with it.
	Context context.Context
}

// use calls f with the member's Machine, which cannot be removed meanwhile. If
// want is set, it must be that Machine.
func (ws *workspace) use(r *http.Request, want id.Machine, f func(access) error) error {
	project, err := id.Parse[id.Project](r.PathValue("project"))
	if err != nil {
		return err
	}
	member, err := id.Parse[id.Member](r.PathValue("member"))
	if err != nil {
		return err
	}
	assigned := func() (m id.Machine, cwd string, err error) {
		err = ws.db.Read(r.Context(), func(tx *store.Tx) error {
			who, err := ws.find(tx, project, member)
			m, cwd = who.Machine, who.Cwd
			return err
		})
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
			// Also if the member is gone or the answer is not known.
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
	} else {
		err = ws.why(r.Context(), machine, err)
	}
	if err != nil && errors.Is(context.Cause(ctx), errReassigned) {
		return errReassigned
	}
	return err
}

// why says what keeps the Machine from being used: "busy" if it helps to wait, and
// "offline" otherwise. "unavailable" is left for what does not work on the Machine.
func (ws *workspace) why(ctx context.Context, m id.Machine, err error) error {
	var st machines.Status
	var health machines.Health
	if e := ws.db.Read(ctx, func(tx *store.Tx) (err error) {
		if st, err = machines.ProvisionStatus(tx, m); err == nil {
			health, err = ws.machines.Health(tx, m)
		}
		return err
	}); e != nil {
		return err // Also if it is being removed.
	}
	switch {
	case st.State == machines.Restarting:
		return problem.Busy.Errorf("%s", strings.TrimSpace("The Machine is restarting. "+cmp.Or(health.Reason, "Try again shortly.")))
	case st.State != machines.Attached && st.Problem == "":
		return problem.Busy.Errorf("The Machine is still being set up. Try again shortly.")
	case st.State != machines.Attached && st.Problem == "setup":
		return problem.Offline.Errorf("The Machine could not be set up, because the project's setup script failed.")
	case st.State != machines.Attached:
		return problem.Offline.Errorf("The Machine could not be set up.")
	case errors.Is(err, problem.Unavailable):
		return problem.Offline.Errorf("%s", err)
	case errors.Is(err, link.ErrUnavailable), errors.Is(err, context.DeadlineExceeded):
		return link.ErrOffline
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
