package team

import (
	"database/sql"
	"errors"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// ManagerMachine returns the Machine of a project's Manager and the directory in
// which the Manager works. Terminals and previews of the owner stay open only while
// the answer is the same. They look again after every change, so whatever changes
// the answer must also mark the member as changed.
func ManagerMachine(tx *store.Tx, p id.Project) (m id.Machine, cwd string, err error) {
	err = tx.QueryRow(`SELECT m.machine, a.cwd FROM members m JOIN agents a ON a.member = m.id AND a.parent IS NULL
		WHERE m.project = ? AND m.role = 'manager'`, p).Scan(&m, &cwd)
	if errors.Is(err, sql.ErrNoRows) {
		err = problem.NotFound.Errorf("there is no project %s", p)
	}
	return m, cwd, err
}
