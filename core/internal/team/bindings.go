package team

import (
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
)

// Binding is a member's Machine assignment. A child shares it.
type Binding struct {
	Project id.Project
	Member  id.Member
	Machine id.Machine
}

// ActiveBindings excludes archived members, not members waiting on a provider.
func ActiveBindings(tx *store.Tx) ([]Binding, error) {
	rows, err := tx.Query(`SELECT project,id,machine FROM members WHERE NOT archived`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Binding
	for rows.Next() {
		var b Binding
		if err = rows.Scan(&b.Project, &b.Member, &b.Machine); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}
