package machines

import (
	"database/sql"
	"errors"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// ProvisionStatus returns just the persisted setup state for a project or
// member view. No script, live connection state, credentials or remote calls.
func ProvisionStatus(tx *store.Tx, m id.Machine) (Status, error) {
	s := Status{ID: m}
	err := tx.QueryRow(`SELECT project, place, folder, state, problem, size, attempt, setup_state, reason, exit_code, coalesce(setup_command,'') FROM machines WHERE id=?`, m).
		Scan(&s.Project, &s.Place, &s.Folder, &s.State, &s.Problem, &s.Size, &s.Setup.Attempt, &s.Setup.State, &s.Setup.Reason, &s.Setup.ExitCode, &s.Setup.Command)
	if errors.Is(err, sql.ErrNoRows) {
		err = problem.NotFound.Errorf("no such Machine")
	}
	return s, err
}
