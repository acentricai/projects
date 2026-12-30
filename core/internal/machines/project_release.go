package machines

import (
	"database/sql"
	"errors"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// BorrowedManager verifies the last binding before retiring a project. A
// deleted member can still have a Machine awaiting confirmed remote cleanup.
func BorrowedManager(tx *store.Tx, p id.Project, m id.Machine) (bool, error) {
	var borrowed, other bool
	err := tx.QueryRow(`SELECT token IS NULL, EXISTS(SELECT 1 FROM machines WHERE project=? AND id<>?)
 FROM machines WHERE project=? AND id=?`, p, m, p, m).Scan(&borrowed, &other)
	if errors.Is(err, sql.ErrNoRows) {
		return false, problem.Conflict.Errorf("the Manager's Machine has changed")
	}
	if err != nil {
		return false, err
	}
	if other {
		return false, problem.Busy.Errorf("other Machines are still assigned to the project")
	}
	return borrowed, nil
}
