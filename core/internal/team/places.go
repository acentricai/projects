package team

import (
	"database/sql"
	"errors"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// MemberPlaces returns only the owner's grants, not the Manager's Machine.
func MemberPlaces(tx *store.Tx, p id.Project) ([]id.Place, bool, error) {
	var explicit bool
	err := tx.QueryRow(`SELECT places_set FROM projects WHERE id=?`, p).Scan(&explicit)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, problem.NotFound
	}
	if err != nil || !explicit {
		return nil, false, err
	}
	rows, err := tx.Query(`SELECT place FROM project_places WHERE project=? AND allowed ORDER BY place`, p)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []id.Place
	for rows.Next() {
		var k id.Place
		if err := rows.Scan(&k); err != nil {
			return nil, false, err
		}
		out = append(out, k)
	}
	return out, true, rows.Err()
}

func setPlaces(tx *store.Tx, p id.Project, places []id.Place) error {
	if _, err := tx.Exec(`UPDATE projects SET places_set=1 WHERE id=?`, p); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE project_places SET allowed=0 WHERE project=?`, p); err != nil {
		return err
	}
	for _, k := range places {
		if _, err := tx.Exec(`INSERT INTO project_places(project,place,allowed) VALUES(?,?,1) ON CONFLICT(project,place) DO UPDATE SET allowed=1`, p, k); err != nil {
			return err
		}
	}
	return nil
}

// BackfillPlaces runs once per old project, after the registry recovers any
// environment key. An upgrade never opens a computer to members.
func BackfillPlaces(tx *store.Tx, registry *places.Registry) error {
	p, err := registry.First(tx)
	if errors.Is(err, problem.NotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	c, err := registry.Get(tx, p)
	if err != nil {
		return err
	}
	if c.State == "disconnected" {
		return nil
	}
	if _, err := tx.Exec(`INSERT INTO project_places(project,place,allowed) SELECT id,?,1 FROM projects WHERE NOT places_set ON CONFLICT(project,place) DO UPDATE SET allowed=1`, p); err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE projects SET places_set=1 WHERE NOT places_set`)
	return err
}

// SandboxAt leaves the setup script common to the project. Until the owner
// selects a size for this place it inherits the project's original size.
func SandboxAt(tx *store.Tx, p id.Project, k id.Place) (size, script string, err error) {
	err = tx.QueryRow(`SELECT coalesce(g.size,p.size),p.setup FROM projects p LEFT JOIN project_places g ON g.project=p.id AND g.place=? WHERE p.id=?`, k, p).Scan(&size, &script)
	if errors.Is(err, sql.ErrNoRows) {
		err = problem.NotFound
	}
	return
}
