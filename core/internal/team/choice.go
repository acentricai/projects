package team

import (
	"slices"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// ErrChanged means that a choice is not the one any more that the caller saw.
var ErrChanged = problem.Conflict.Errorf("this was changed meanwhile")

// Selection is what an agent uses from its next turn on.
type Selection struct {
	Agent    id.Agent
	Choice   accounts.Choice
	revision int64
}

// Selections returns those of a member and all its subagents, the member's own
// first, and what the project allows.
func Selections(tx *store.Tx, m id.Member) ([]Selection, accounts.Grants, error) {
	agents, err := ids(tx.Query(`SELECT id FROM agents WHERE member=? ORDER BY parent IS NOT NULL, created, id`, m))
	if err != nil {
		return nil, nil, err
	}
	if len(agents) == 0 {
		return nil, nil, problem.NotFound.Errorf("there is no such member")
	}
	var list []Selection
	var grants accounts.Grants
	for _, a := range agents {
		c, g, revision, err := Assignment(tx, a)
		if err != nil {
			return nil, nil, err
		}
		list, grants = append(list, Selection{a, c, revision}), g
	}
	return list, grants, nil
}

// SetSelections saves checked choices for a member and its subagents. Change only
// the choices of what Selections returned: if anything that they depend on has
// changed since, this returns ErrChanged. All of them use the account of the
// member. A running turn keeps its choice.
func (s *Service) SetSelections(tx *store.Tx, m id.Member, before, next []Selection) error {
	now, _, err := Selections(tx, m)
	if err != nil {
		return err
	}
	if !slices.Equal(now, before) {
		return ErrChanged
	}
	account := next[0].Choice.Account
	for i, n := range next {
		if n.Agent != before[i].Agent || n.Choice.Account != account || n.Choice.Model == "" {
			return problem.Invalid.Errorf("the choices do not belong to the member")
		}
		if n.Choice == before[i].Choice {
			continue
		}
		if _, err := tx.Exec(`UPDATE agents SET model=?, reasoning=?, persistent=?, revision=revision+1 WHERE id=?`,
			n.Choice.Model, n.Choice.Reasoning, n.Choice.Persistent, n.Agent); err != nil {
			return err
		}
	}
	if slices.Equal(next, before) {
		return nil
	}
	if _, err := tx.Exec(`UPDATE members SET account=?, revision=revision+1 WHERE id=?`, account, m); err != nil {
		return err
	}
	return s.touch(tx, "", m)
}
