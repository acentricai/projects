package machines

import (
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// AttachAt takes the ID reserved by an install link, rather than a new ID.
func (s *Service) AttachAt(tx *store.Tx, m id.Machine, h id.Host) error {
	if m == "" || h == "" {
		return problem.Invalid.Errorf("expected a Machine and Host")
	}
	p, err := s.registry.Enroll(tx, m, h)
	if err != nil {
		return err
	}
	result, err := tx.Exec(`INSERT INTO machines(id,host,place) VALUES(?,?,?) ON CONFLICT DO NOTHING`, m, h, p)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return problem.Conflict.Errorf("Machine or Host already attached")
	}
	return s.log.Touch(tx, events.Machine, string(m))
}

type Personal struct {
	ID      id.Machine
	Host    id.Host
	Project id.Project
	Busy    bool
}

// Include offline and assigned personal computers, never Boat environments.
func (s *Service) PersonalComputers(tx *store.Tx) ([]Personal, error) {
	rows, err := tx.Query(`SELECT id,host,project,command_holds>0 FROM machines WHERE token IS NULL AND state='attached' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Personal
	for rows.Next() {
		var p Personal
		if err := rows.Scan(&p.ID, &p.Host, &p.Project, &p.Busy); err != nil {
			return nil, err
		}
		p.Busy = p.Busy || s.busy(p.ID)
		all = append(all, p)
	}
	return all, rows.Err()
}

// RemovePersonal and hosts.Disconnect commit together. There is no remote
// compute to destroy and no gap in which a reinstall could see the old row.
func (s *Service) RemovePersonal(tx *store.Tx, m id.Machine) (id.Host, error) {
	r, err := load(tx, m)
	if err != nil {
		return "", err
	}
	if r.token != "" || r.State != Attached || r.Project != "" || r.holds > 0 || s.busy(m) {
		return "", problem.Conflict.Errorf("Machine is in use")
	}
	if _, err := tx.Exec(`DELETE FROM machines WHERE id=?`, m); err != nil {
		return "", err
	}
	if err := s.registry.Remove(tx, r.Place); err != nil {
		return "", err
	}
	return r.Host, s.log.Touch(tx, events.Machine, string(m))
}
