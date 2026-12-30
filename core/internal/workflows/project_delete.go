package workflows

import (
	"errors"
	"strings"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/network"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// DeleteProject commits the deletion and all cleanup intents together. Boat
// and template cleanup run later, even after a crash. A borrowed computer is
// unassigned immediately; no delayed work may touch a new assignment.
func (s Provisioning) DeleteProject(tx *store.Tx, group *team.Service, key id.Project, name string) error {
	if strings.TrimSpace(name) == "" {
		return problem.Invalid.Errorf("confirm the current project name")
	}
	p, err := team.ProjectByID(tx, key)
	if errors.Is(err, problem.NotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if p.Name != name {
		return problem.Conflict.Errorf("the name does not match the project")
	}
	agents, err := team.Agents(tx, p.ID)
	if err != nil {
		return err
	}
	if len(agents) != 1 {
		return problem.Busy.Errorf("remove other members and subagents first")
	}
	if err := s.Loop.CheckExports(tx, p.ID, ""); err != nil {
		return err
	}
	if err := s.Loop.CheckDeleting(tx, agents); err != nil {
		return err
	}
	status, err := s.Loop.Status(tx, agents)
	if err != nil {
		return err
	}
	st := status[p.Agent]
	if st.Inputs > 0 && st.Activity == loop.Idle && st.Problem == "" && st.Waiting == "" {
		return problem.Busy.Errorf("the Manager still has work in progress")
	}
	borrowed, err := machines.BorrowedManager(tx, p.ID, p.Machine)
	if err != nil {
		return err
	}
	if err := s.Machines.DeleteTemplate(tx, p.ID); err != nil {
		return err
	}
	if borrowed {
		err = s.Machines.Unassign(tx, p.Machine, p.ID)
	} else {
		err = s.Machines.RemoveSandbox(tx, p.Machine, p.ID)
	}
	if err != nil {
		return err
	}
	if err := network.Release(tx, p.Machine); err != nil {
		return err
	}
	if err := s.Log.DropProject(tx, p.ID); err != nil {
		return err
	}
	return group.DeleteProject(tx, p)
}
