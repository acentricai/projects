package workflows

import (
	"context"
	"slices"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// UpdateChild keeps name, directory and next-turn choice atomic. A rename
// during validation must not redirect an edit to a different child.
func (d Delegation) UpdateChild(ctx context.Context, ref string, o ChildOptions) (team.Subject, error) {
	var child team.Subject
	var plan move
	if o.Model != "" || o.Reasoning != nil {
		var grants accounts.Grants
		err := d.DB.Read(ctx, func(tx *store.Tx) error {
			parent, err := d.parent(tx)
			if err != nil {
				return err
			}
			child, err = team.Child(tx, parent, ref)
			if err != nil {
				return err
			}
			plan.before, grants, err = team.Selections(tx, parent.Member)
			return err
		})
		if err != nil {
			return team.Subject{}, err
		}
		i := slices.IndexFunc(plan.before, func(x team.Selection) bool { return x.Agent == child.Agent })
		next, err := d.choose(ctx, plan.before[i], grants, o)
		if err != nil {
			return team.Subject{}, err
		}
		plan.next = slices.Clone(plan.before)
		plan.next[i].Choice = next
	} else if o.Name == nil && o.Cwd == nil {
		return team.Subject{}, problem.Invalid.Errorf("no settings to change")
	}
	err := d.DB.Write(ctx, func(tx *store.Tx) error {
		parent, err := d.parent(tx)
		if err != nil {
			return err
		}
		current, err := team.Child(tx, parent, ref)
		if err != nil {
			return err
		}
		if plan.next != nil {
			if current != child {
				return team.ErrChanged
			}
			if open, err := loop.Unsettled(tx, plan.changed()); err != nil {
				return err
			} else if open {
				return problem.Busy.Errorf("it is not known yet how the last turn ended, try again when that is settled")
			}
			if err := d.Mail.move(tx, parent.Member, plan); err != nil {
				return err
			}
		}
		if o.Cwd != nil {
			status, err := d.Loop.Status(tx, []id.Agent{current.Agent})
			if err != nil {
				return err
			}
			if s := status[current.Agent]; s.Phase != "" || s.Run != "" {
				return problem.Busy.Errorf("cannot change the working directory during a turn")
			}
		}
		if o.Name != nil || o.Cwd != nil {
			if err := d.Team.EditChild(tx, current, o.Name, o.Cwd); err != nil {
				return err
			}
		}
		child, err = team.Find(tx, current.Agent)
		return err
	})
	if err != nil {
		return team.Subject{}, err
	}
	return child, nil
}
