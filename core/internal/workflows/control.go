package workflows

import (
	"errors"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// Pause stops one agent and its running turn. Its subagents and the commands that
// it has started continue.
func (s Members) Pause(tx *store.Tx, who team.Subject) error {
	if who.Archived {
		return problem.Conflict.Errorf("%s is archived", who.Address())
	}
	return s.Loop.Pause(tx, who.Agent)
}

// Resume continues one agent at once, whatever stopped it.
func (s Members) Resume(tx *store.Tx, who team.Subject) error {
	if who.Archived {
		return problem.Conflict.Errorf("%s is archived", who.Address())
	}
	return s.Loop.Resume(tx, who.Agent)
}

// Archive puts a member to rest with its subagents and automations, or only one
// subagent. Running turns end. Commands continue, and nothing is lost: waiting
// messages, pauses and the Machine stay as they are. The Manager is never archived.
// Mail.Reopen undoes it.
func (s Members) Archive(tx *store.Tx, who team.Subject) error {
	if who.Role != team.Member && who.Role != team.Subagent {
		return problem.Denied.Errorf("only members and subagents can be archived")
	}
	if who.Archived {
		return nil
	}
	agents := []id.Agent{who.Agent}
	if who.Role == team.Member {
		member, err := team.FindMember(tx, who.Project, who.Member)
		if err != nil {
			return err
		}
		for _, sub := range member.Subagents {
			agents = append(agents, sub.Agent)
		}
	}
	states, err := s.Loop.Status(tx, agents)
	if err != nil {
		return err
	}
	var runs []id.Run
	for _, st := range states {
		if st.Run != "" {
			runs = append(runs, st.Run)
		}
	}
	if err := errors.Join(s.Team.SetArchived(tx, who.Agent, true), s.Loop.Interrupt(tx, runs)); err != nil || who.Role == team.Subagent {
		return err
	}
	return errors.Join(
		s.Automations.SetArchived(tx, who.Member, true),
		s.Log.Record(tx, events.Event{Project: who.Project, Member: who.Member, Type: events.MemberArchived}),
	)
}
