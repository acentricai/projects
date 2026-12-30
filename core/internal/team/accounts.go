package team

import (
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
)

// AccountInUse includes archived members. Revoking a grant does not change
// the assignment of a member, so neither check subsumes the other.
func AccountInUse(tx *store.Tx, k id.Account) (used bool, err error) {
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM members WHERE account=?) OR EXISTS(SELECT 1 FROM grants WHERE account=?)`, k, k).Scan(&used)
	return
}
