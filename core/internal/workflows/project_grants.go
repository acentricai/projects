package workflows

import (
	"context"
	"slices"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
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
