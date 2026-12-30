package workflows

import (
	"context"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// Delegation rechecks the caller, including its running command, on both
// sides of a provider call. No transaction waits for the provider.
type Delegation struct {
	Mail
	Loop    *loop.Service
	Resolve func(*store.Tx) (team.Subject, error)
}

func (d Delegation) parent(tx *store.Tx) (team.Subject, error) {
	who, err := d.Resolve(tx)
	if err == nil && (who.Role != team.Member || who.Archived) {
		err = problem.Denied.Errorf("only active members can manage subagents")
	}
	return who, err
}

// ChildOptions never carries an account or instructions. Nil leaves a field
// unchanged. A new child starts with the parent's model, reasoning and cwd.
type ChildOptions struct {
	Name, Cwd        *string
	Model, Reasoning string
}

func (d Delegation) choose(ctx context.Context, base team.Selection, grants accounts.Grants, o ChildOptions) (accounts.Choice, error) {
	next := base.Choice
	if o.Model != "" && o.Model != next.Model {
		if o.Reasoning == "" {
			choice, err := d.Accounts.InitialChoice(ctx, next.Account, o.Model, grants)
			if err != nil {
				return accounts.Choice{}, unchecked(ctx, err)
			}
			return choice, nil
		}
		next.Model = o.Model
	}
	if o.Reasoning != "" {
		next.Persistent = o.Reasoning == "persistent"
		next.Reasoning = provider.Reasoning(o.Reasoning)
		if next.Persistent {
			next.Reasoning = ""
		}
	}
	checked, err := Choose(ctx, d.Accounts, []team.Selection{base}, grants, next)
	if err != nil {
		return accounts.Choice{}, err
	}
	return checked[0].Choice, nil
}

// CreateChild commits the new agent and its opening private message (including
// the loop input) together. Only the commit can wake the child.
func (d Delegation) CreateChild(ctx context.Context, o ChildOptions, brief string) (team.Subject, error) {
	var parent team.Subject
	var base team.Selection
	var grants accounts.Grants
	err := d.DB.Read(ctx, func(tx *store.Tx) error {
		var err error
		if parent, err = d.parent(tx); err != nil {
			return err
		}
		list, g, err := team.Selections(tx, parent.Member)
		if err != nil {
			return err
		}
		base, grants = list[0], g
		return nil
	})
	if err != nil {
		return team.Subject{}, err
	}
	choice, err := d.choose(ctx, base, grants, o)
	if err != nil {
		return team.Subject{}, err
	}
	n := team.NewSubagent{Choice: choice}
	if o.Name != nil {
		if *o.Name == "" {
			return team.Subject{}, problem.Invalid.Errorf("expected a subagent name")
		}
		n.Name = *o.Name
	}
	if o.Cwd != nil {
		n.Cwd = *o.Cwd
	}
	var child team.Subject
	err = d.DB.Write(ctx, func(tx *store.Tx) error {
		current, err := d.parent(tx)
		if err != nil {
			return err
		}
		list, _, err := team.Selections(tx, current.Member)
		if err != nil {
			return err
		}
		// Only the parent matters here. Concurrent sibling creations are fine.
		if current != parent || list[0] != base {
			return team.ErrChanged
		}
		if child, err = d.Team.CreateSubagent(tx, current, n); err != nil {
			return err
		}
		fault.Point("subagents/create/before-brief")
		_, err = d.Messages.Append(tx, messages.Draft{From: current, To: string(child.Agent), Content: brief, Key: "brief:" + string(child.Agent)})
		return err
	})
	if err != nil {
		return team.Subject{}, err
	}
	return child, nil
}
