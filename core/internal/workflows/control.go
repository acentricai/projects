package workflows

import (
	"context"
	"crypto/sha256"
	"errors"
	"strconv"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/network"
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

// Abandon continues an agent without a turn that Core cannot settle, see
// loop.Service.Abandon. The turn is of the member that find returns or of one of its
// subagents, or of the subagent that it returns.
func (s Members) Abandon(ctx context.Context, find Who, run id.Run) error {
	return s.Loop.Abandon(ctx, run, func(tx *store.Tx, of team.Subject) error {
		who, err := find(tx)
		if err != nil {
			return err
		}
		if of.Project != who.Project || of.Member != who.Member || who.Role == team.Subagent && of.Agent != who.Agent {
			return problem.NotFound.Errorf("there is no such turn")
		}
		return nil
	})
}

// Delete removes a member for good, with its subagents, conversation, automations
// and Machine. Its events stay. Only the owner can do this. Turns and exports
// must finish first. Commands end with the sandbox, even if Core stops now.
func (s Members) Delete(tx *store.Tx, who team.Subject) error {
	if who.Role != team.Member {
		return problem.Denied.Errorf("only members can be deleted")
	}
	member, err := team.FindMember(tx, who.Project, who.Member)
	if err != nil {
		return err
	}
	if err := s.Loop.CheckExports(tx, member.Project, member.Member); err != nil {
		return err
	}
	if err := s.Loop.CheckDeleting(tx, member.Agents()); err != nil {
		return err
	}
	if err := s.Machines.RemoveSandbox(tx, member.Machine, member.Project); err != nil {
		return err
	}
	return errors.Join(network.Release(tx, member.Machine), s.Team.DeleteMember(tx, member.Subject))
}

// RetrySetup prepares the Machine of a member again after a failure, see
// Provisioning.RetrySetup. A failure that comes meanwhile is not the one it repeats.
// A request with a key that was used before does nothing.
func (s Members) RetrySetup(ctx context.Context, find Who, key string, latest bool) (member team.Subject, err error) {
	if err = s.DB.Read(ctx, func(tx *store.Tx) error { member, err = find(tx); return err }); err != nil {
		return member, err
	}
	seen, err := s.Machines.Status(ctx, member.Machine)
	if err != nil {
		return member, err
	}
	return member, s.DB.Write(ctx, func(tx *store.Tx) error {
		if member, err = find(tx); err != nil {
			return err
		}
		again := Provisioning{Log: s.Log, Machines: s.Machines, Loop: s.Loop}
		if key == "" {
			return again.RetrySetup(tx, member, seen, latest)
		}
		r := store.Request{Scope: string(member.Member), Actor: string(team.Human), Operation: "members.provision", Key: key, Digest: sha256.Sum256(strconv.AppendBool(nil, latest))}
		if _, found, err := store.Replay(tx, r); err != nil || found {
			return err
		}
		return errors.Join(again.RetrySetup(tx, member, seen, latest), store.Save(tx, r, ""))
	})
}

// Archive puts a member to rest with its subagents and automations, or only one
// subagent. Running turns end. Commands continue, and nothing is lost: waiting
// messages, pauses and the Machine stay as they are. Only project deletion can archive a Manager.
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
		agents = member.Agents()
	}
	return s.archive(tx, who, agents)
}

func (s Members) archive(tx *store.Tx, who team.Subject, agents []id.Agent) error {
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
