package workflows

import (
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// CreateProject records a project, its Manager and the Machine assignment
// together. Recheck the key and all mutable facts after validating the model.
func CreateProject(tx *store.Tx, ms *machines.Service, group *team.Service, req store.Request, n team.NewProject) (team.Project, error) {
	if prior, ok, err := store.Replay(tx, req); ok || err != nil {
		if err != nil {
			return team.Project{}, err
		}
		return Project(tx, id.Project(prior))
	}
	for a := range n.Grants {
		if _, err := accounts.Get(tx, a); err != nil {
			return team.Project{}, err
		}
	}
	m := n.Manager.Machine
	h, err := ms.Host(tx, m)
	if err != nil {
		return team.Project{}, err
	}
	if ok, err := hosts.Registered(tx, h); err != nil {
		return team.Project{}, err
	} else if !ok {
		return team.Project{}, problem.NotFound.Errorf("the Host is no longer enrolled")
	}
	if busy, err := team.MachineAssigned(tx, m); err != nil {
		return team.Project{}, err
	} else if busy {
		return team.Project{}, problem.Busy.Errorf("the Machine is already assigned")
	}
	who, err := group.CreateProject(tx, n)
	if err != nil {
		return team.Project{}, err
	}
	if err = ms.Assign(tx, m, who.Project); err != nil {
		return team.Project{}, err
	}
	if err = store.Save(tx, req, string(who.Project)); err != nil {
		return team.Project{}, err
	}
	return Project(tx, who.Project)
}

func Project(tx *store.Tx, p id.Project) (team.Project, error) {
	rows, err := team.Projects(tx)
	if err != nil {
		return team.Project{}, err
	}
	for _, r := range rows {
		if r.ID == p {
			return r, nil
		}
	}
	return team.Project{}, problem.NotFound.Errorf("the project no longer exists")
}
