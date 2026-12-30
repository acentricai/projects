package team

import (
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
)

// Project is a project with its Manager.
type Project struct {
	ID       id.Project
	Name     string
	Timezone string
	Manager  id.Member
	Agent    id.Agent // Of the Manager.
}

// Projects returns all projects, oldest first.
func Projects(tx *store.Tx) ([]Project, error) {
	rows, err := tx.Query(`SELECT p.id, p.name, p.timezone, m.id, a.id FROM projects p JOIN members m ON m.project = p.id AND m.role = 'manager'
 JOIN agents a ON a.member = m.id AND a.parent IS NULL ORDER BY p.number`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Project
	for rows.Next() {
		var p Project
		if err := rows.Scan(&p.ID, &p.Name, &p.Timezone, &p.Manager, &p.Agent); err != nil {
			return nil, err
		}
		all = append(all, p)
	}
	return all, rows.Err()
}

// MachineAssigned says whether a member works on this Machine. An archived member
// keeps its Machine.
func MachineAssigned(tx *store.Tx, m id.Machine) (assigned bool, err error) {
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM members WHERE machine=?)`, m).Scan(&assigned)
	return assigned, err
}
