package team

import (
	"database/sql"
	"errors"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// Project is a project with its Manager.
type Project struct {
	ID          id.Project
	Name        string
	Timezone    string
	Manager     id.Member
	MemberCount int
	Agent       id.Agent // Of the Manager.
	Machine     id.Machine
	Gradient    int
	Avatar      string // Picture version, or empty for a gradient.
	Revision    int64
}

const projectQuery = `SELECT p.id, p.name, p.timezone, m.id, a.id, m.machine, p.gradient, p.avatar, p.settings_revision,
 (SELECT count(*) FROM members WHERE project=p.id AND role='member')
 FROM projects p JOIN members m ON m.project = p.id AND m.role = 'manager'
 JOIN agents a ON a.member = m.id AND a.parent IS NULL `

func (p *Project) scan(row interface{ Scan(...any) error }) error {
	err := row.Scan(&p.ID, &p.Name, &p.Timezone, &p.Manager, &p.Agent, &p.Machine, &p.Gradient, &p.Avatar, &p.Revision, &p.MemberCount)
	if errors.Is(err, sql.ErrNoRows) {
		return problem.NotFound.Errorf("the project no longer exists")
	}
	return err
}

func ProjectByID(tx *store.Tx, key id.Project) (Project, error) {
	var p Project
	err := p.scan(tx.QueryRow(projectQuery+`WHERE p.id=?`, key))
	return p, err
}

func Description(tx *store.Tx, key id.Project) (text string, err error) {
	err = tx.QueryRow(`SELECT description FROM projects WHERE id=?`, key).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		err = problem.NotFound.Errorf("the project no longer exists")
	}
	return text, err
}

// Projects returns all projects, oldest first, without scripts or image bytes.
func Projects(tx *store.Tx) ([]Project, error) {
	rows, err := tx.Query(projectQuery + `ORDER BY p.number`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Project
	for rows.Next() {
		var p Project
		if err := p.scan(rows); err != nil {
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

// A blank timezone takes the owner's current setting. Once stored the
// project does not follow later changes to the owner's profile.
func projectZone(tx *store.Tx, name string) (string, error) {
	if name != "" {
		return timezone(name)
	}
	owner, err := GetOwner(tx)
	return owner.Timezone, err
}
