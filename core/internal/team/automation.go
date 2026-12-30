package team

import (
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
)

// Primary returns the member's first agent, or the Manager for an empty member ID.
func Primary(tx *store.Tx, p id.Project, m id.Member) (Subject, error) {
	if m == "" {
		return subject(tx.QueryRow(subjects+`WHERE m.project=? AND m.role='manager' AND a.parent IS NULL`, p))
	}
	return subject(tx.QueryRow(subjects+`WHERE m.project=? AND m.id=? AND a.parent IS NULL`, p, m))
}

// Timezone is the project's current default for schedules.
func Timezone(tx *store.Tx, p id.Project) (zone string, err error) {
	err = tx.QueryRow(`SELECT timezone FROM projects WHERE id=?`, p).Scan(&zone)
	return zone, err
}
