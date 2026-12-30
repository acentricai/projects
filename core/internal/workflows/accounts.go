package workflows

import (
	"context"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// RemoveAccount refuses removal even if a member with an unfinished turn
// has changed its account and lost the old grant.
func RemoveAccount(ctx context.Context, s *accounts.Service, k id.Account) error {
	return s.Remove(ctx, k, func(tx *store.Tx, k id.Account) (bool, error) {
		if used, err := loop.InUse(tx, k); used || err != nil {
			return used, err
		}
		return team.AccountInUse(tx, k)
	})
}
