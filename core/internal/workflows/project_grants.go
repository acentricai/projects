package workflows

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func sameRule(a, b *accounts.ModelGrant) bool {
	return a != nil && b != nil && a.DisablePersistent == b.DisablePersistent && slices.Equal(a.DisabledReasoning, b.DisabledReasoning)
}

// CheckGrantChanges asks for a fresh catalog only when granting access or
// editing a rule. The owner can always revoke or retain an unavailable model.
func CheckGrantChanges(ctx context.Context, ac *accounts.Service, k id.Account, before, inactive, next map[string]*accounts.ModelGrant) error {
	if err := (accounts.Grants{k: next}).Validate(); err != nil {
		return err
	}
	var catalog map[string]accounts.Model
	for key, rule := range next {
		if rule == nil {
			return accounts.ErrInvalid
		}
		old := before[key]
		if sameRule(old, rule) {
			continue
		}
		if old == nil {
			old = inactive[key]
			if old != nil && !sameRule(old, rule) {
				return accounts.ErrDenied
			}
		}
		if catalog == nil {
			rows, err := ac.Models(ctx, k)
			if err != nil {
				return err
			}
			catalog = make(map[string]accounts.Model, len(rows))
			for _, model := range rows {
				catalog[model.ID] = model
			}
		}
		row, ok := catalog[key]
		if !ok {
			return accounts.ErrDenied
		}
		if old == nil {
			old = &accounts.ModelGrant{}
		}
		if len(rule.DisabledReasoning) != 0 && (row.Reasoning == nil || row.Persistent == nil) || rule.DisablePersistent && row.Persistent == nil {
			var err error
			row, err = ac.ModelControls(ctx, k, key, &accounts.ModelGrant{})
			if err != nil {
				return err
			}
		}
		persistent := row.Persistent != nil && *row.Persistent
		if rule.DisablePersistent && !old.DisablePersistent && !persistent {
			return accounts.ErrInvalid
		}
		for i, level := range rule.DisabledReasoning {
			if slices.Contains(rule.DisabledReasoning[:i], level) || !slices.Contains(old.DisabledReasoning, level) && !slices.Contains(row.Reasoning, level) {
				return accounts.ErrInvalid
			}
		}
		// An explicit list of efforts must leave at least one usable setting.
		allowed := persistent && !rule.DisablePersistent
		for _, level := range row.Reasoning {
			allowed = allowed || !slices.Contains(rule.DisabledReasoning, level)
		}
		if !allowed && len(row.Reasoning) > 0 {
			return accounts.ErrInvalid
		}
	}
	return nil
}

// GrantEdit targets one account. A confirmation belongs to the exact choice
// shown to the owner, not to an assignment that replaced it during discovery.
type GrantEdit struct {
	Before, Next map[string]*accounts.ModelGrant
	Confirmed    *accounts.Choice
}

type GrantResult struct {
	team.ProjectAccess
	Confirm bool
}

func EditGrants(ctx context.Context, db *store.DB, ac *accounts.Service, group *team.Service, engine *loop.Service, p id.Project, k id.Account, in GrantEdit) (GrantResult, error) {
	var current GrantResult
	load := func(tx *store.Tx) error {
		if _, err := accounts.Get(tx, k); err != nil {
			return err
		}
		var err error
		current.ProjectAccess, err = team.Access(tx, p)
		return err
	}
	if err := db.Read(ctx, load); err != nil {
		return current, err
	}
	if !maps.EqualFunc(current.Grants[k], in.Before, sameRule) {
		return current, problem.Conflict
	}
	if maps.EqualFunc(in.Before, in.Next, sameRule) {
		return current, nil
	}
	revision := current.Revision
	if err := CheckGrantChanges(ctx, ac, k, in.Before, current.Inactive[k], in.Next); err != nil {
		if errors.Is(err, accounts.ErrDenied) {
			return current, problem.Conflict
		}
		return current, err
	}
	err := db.Write(ctx, func(tx *store.Tx) error {
		if err := load(tx); err != nil {
			return err
		}
		if current.Revision != revision {
			return problem.Conflict
		}
		next := maps.Clone(current.Grants)
		if len(in.Next) == 0 {
			delete(next, k)
		} else {
			next[k] = in.Next
		}
		c := current.Manager
		if c.Account == k && current.Grants[k][c.Model] != nil && !loop.StillAllowed(c, current.Grants, next) && (in.Confirmed == nil || *in.Confirmed != c) {
			current.Confirm = true
			return problem.Conflict
		}
		if err := group.SaveAccess(tx, p, k, current.ProjectAccess, next); err != nil {
			return err
		}
		agents, err := team.Agents(tx, p)
		if err != nil {
			return err
		}
		if err = engine.GrantsChanged(tx, agents, current.Grants, next); err != nil {
			return err
		}
		return load(tx)
	})
	return current, err
}
