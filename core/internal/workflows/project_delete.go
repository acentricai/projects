package workflows

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/network"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// DeleteProject first archives everyone. Cancellation runs after that commit,
// so wait for turns to settle outside the writer. On a crash or a conflict
// the project remains archived and a retry starts from the same checks.
func (s Members) DeleteProject(ctx context.Context, key id.Project, name string) error {
	if strings.TrimSpace(name) == "" {
		return problem.Invalid.Errorf("confirm the current project name")
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		var archived bool
		err := s.DB.Write(ctx, func(tx *store.Tx) (err error) {
			archived, err = s.deleteStep(tx, key, name)
			return err
		})
		if err == nil && archived {
			fault.Point("workflows/delete/after-archive")
			if time.Now().After(deadline) {
				return problem.Conflict.Errorf("the project is still changing; try deleting it again")
			}
			continue
		}
		if !errors.Is(err, problem.Busy) {
			return err
		}
		if time.Now().After(deadline) {
			return problem.Conflict.Errorf("%s; try deleting the project again", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Check the name and load the whole family again each time: a message can
// reopen an archived member and the owner may have added another one.
func (s Members) deleteStep(tx *store.Tx, key id.Project, name string) (bool, error) {
	p, err := team.ProjectByID(tx, key)
	if errors.Is(err, problem.NotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if p.Name != name {
		return false, problem.Invalid.Errorf("the name does not match the project")
	}
	all, err := team.Members(tx, p.ID)
	if err != nil {
		return false, err
	}
	var changed bool
	var agents []id.Agent
	for _, member := range all {
		group := member.Agents()
		agents = append(agents, group...)
		if !member.Archived {
			if err := s.archive(tx, member.Subject, group); err != nil {
				return false, err
			}
			changed = true
		}
	}
	if changed {
		return true, nil
	}
	if err := s.Loop.CheckExports(tx, p.ID, ""); err != nil {
		return false, err
	}
	if err := s.Loop.CheckDeleting(tx, agents); err != nil {
		return false, err
	}
	return false, s.retireProject(tx, p, all)
}

// All member and project removals commit together. The sandbox workers
// finish remote cleanup even if Core stops right after this transaction.
func (s Members) retireProject(tx *store.Tx, p team.Project, all []team.Family) error {
	for _, member := range all {
		if member.Role == team.Member {
			if err := s.Delete(tx, member.Subject); err != nil {
				return err
			}
		}
	}
	borrowed, err := machines.BorrowedManager(tx, p.ID, p.Machine)
	if err != nil {
		return err
	}
	if borrowed {
		err = s.Machines.Unassign(tx, p.Machine, p.ID)
		if errors.Is(err, problem.Busy) {
			return problem.Conflict.Errorf("your computer is still in use; close open terminals and previews and try again")
		}
	} else {
		err = s.Machines.RemoveSandbox(tx, p.Machine, p.ID)
	}
	if err != nil {
		return err
	}
	if err := s.Machines.DeleteTemplate(tx, p.ID); err != nil {
		return err
	}
	if err := network.Release(tx, p.Machine); err != nil {
		return err
	}
	if err := s.Log.DropProject(tx, p.ID); err != nil {
		return err
	}
	return s.Team.DeleteProject(tx, p)
}
