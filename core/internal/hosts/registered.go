package hosts

import (
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
)

// Registered checks durable enrollment, not whether a connection is up. A
// revocation takes effect before the old connection has finished closing.
func Registered(tx *store.Tx, h id.Host) (bool, error) {
	var enrolled bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM hosts WHERE id=? AND installing IS NULL)`, h).Scan(&enrolled)
	return enrolled, err
}
