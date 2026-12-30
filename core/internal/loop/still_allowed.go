package loop

import "github.com/acentricai/projects/core/internal/accounts"

// StillAllowed checks an assignment against the same rule used for cancelling
// active turns. A newly restricted implicit effort also needs confirmation.
func StillAllowed(c accounts.Choice, before, after accounts.Grants) bool {
	return stillAllowed(c, before, after)
}
