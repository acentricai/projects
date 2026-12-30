package team

import (
	"database/sql"
	"errors"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// OnMachine returns the Manager or member that works on a Machine.
func OnMachine(tx *store.Tx, m id.Machine) (Subject, error) {
	return subject(tx.QueryRow(subjects+`WHERE m.machine=? AND a.parent IS NULL`, m))
}

// Sandbox returns the size and the setup script of the sandboxes that a project
// creates from now on.
func Sandbox(tx *store.Tx, p id.Project) (size, setup string, err error) {
	err = tx.QueryRow(`SELECT size, setup FROM projects WHERE id=?`, p).Scan(&size, &setup)
	if errors.Is(err, sql.ErrNoRows) {
		err = problem.NotFound.Errorf("there is no such project")
	}
	return size, setup, err
}

// SandboxSize returns the size of the sandboxes that a project creates.
func SandboxSize(tx *store.Tx, p id.Project) (string, error) {
	var size string
	err := tx.QueryRow(`SELECT size FROM projects WHERE id=?`, p).Scan(&size)
	if errors.Is(err, sql.ErrNoRows) {
		err = problem.NotFound.Errorf("there is no such project")
	}
	return size, err
}

// Creator says who has added a member: Human or Manager.
func Creator(tx *store.Tx, m id.Member) (by Role, err error) {
	err = tx.QueryRow(`SELECT creator FROM members WHERE id=?`, m).Scan(&by)
	if errors.Is(err, sql.ErrNoRows) {
		err = problem.NotFound.Errorf("there is no such member")
	}
	return by, err
}
