package workflows

import (
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// CreateProject reserves or borrows one Machine and publishes the project,
// Manager, network and receipt together. Only the committed reservation lets
// machines allocate compute, even if Core dies before answering the owner.
func CreateProject(tx *store.Tx, ms *machines.Service, group *team.Service, req store.Request, n team.NewProject) (id.Project, error) {
	if prior, ok, err := store.Replay(tx, req); ok || err != nil {
		return id.Project(prior), err
	}
	if n.ManagerPlace != "" {
		if n.Manager.Machine != "" {
			return "", problem.Invalid
		}
		c, err := ms.Place(tx, n.ManagerPlace)
		if err != nil {
			return "", err
		}
		n.Manager.Machine = c.Machine
		if n.Places == nil {
			n.Places = &[]id.Place{}
		}
	} else if (n.Size == "") == (n.Manager.Machine == "") {
		return "", problem.Invalid.Errorf("choose a Machine or a sandbox size")
	}
	n.ID = id.New[id.Project]()
	if n.Places != nil {
		if err := CheckPlaces(tx, ms, *n.Places); err != nil {
			return "", err
		}
	}
	if n.Manager.Machine != "" {
		if n.Size != "" || n.Folder != "" {
			return "", problem.Invalid.Errorf("an existing Machine already has its folder")
		}

		h, err := ms.Host(tx, n.Manager.Machine)
		if err != nil {
			return "", err
		}
		if ok, err := hosts.Registered(tx, h); err != nil {
			return "", err
		} else if !ok {
			return "", problem.NotFound.Errorf("the Host is no longer enrolled")
		}
		if err := ms.Assign(tx, n.Manager.Machine, n.ID); err != nil {
			return "", err
		}
	} else {
		spec, err := placement(tx, ms, n.ID, n.ManagerPlace, n.Name, "manager", n.Size, n.Folder)
		if err != nil {
			return "", err
		}
		m, err := ms.Reserve(tx, spec)
		if err != nil {
			return "", err
		}
		n.Manager.Machine = m
		if err := ms.Provision(tx, m); err != nil {
			return "", err
		}
	}
	if n.Places == nil {
		connected, err := ms.Connected(tx)
		if err != nil {
			return "", err
		}
		if connected {
			first, err := ms.First(tx)
			if err != nil {
				return "", err
			}
			n.Places = &[]id.Place{first}
		}
	}
	if _, err := group.CreateProject(tx, n); err != nil {
		return "", err
	}
	return n.ID, store.Save(tx, req, string(n.ID))
}

// RetryProject rechecks the exact failed setup attempt in the operator's
// project. Replaying a retry never acts on a later failure.
func (s Provisioning) RetryProject(tx *store.Tx, p id.Project, req store.Request, attempt int, latest bool) error {
	if _, ok, err := store.Replay(tx, req); ok || err != nil {
		return err
	}
	manager, err := team.Primary(tx, p, "")
	if err != nil {
		return err
	}
	st, err := machines.ProvisionStatus(tx, manager.Machine)
	if err != nil {
		return err
	}
	if st.Setup.Attempt != attempt {
		return problem.Conflict.Errorf("the setup attempt has changed")
	}
	if err := s.RetrySetup(tx, manager, st, latest); err != nil {
		return err
	}
	return store.Save(tx, req, string(p))
}
