package machines

import (
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
)

// IsBoat reports whether this assignment is a Boat sandbox. Never expose
// setup or allocation details in the agent's prompt, or wake a Machine.
func (s *Service) IsBoat(tx *store.Tx, m id.Machine) (yes bool, err error) {
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM machines WHERE id=? AND token IS NOT NULL)`, m).Scan(&yes)
	return yes, err
}
