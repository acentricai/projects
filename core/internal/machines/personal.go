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
	result, err := tx.Exec(`INSERT INTO machines(id,host) VALUES(?,?) ON CONFLICT DO NOTHING`, m, h)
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

// Only attached Machines exist at this stage. List them even if offline or
// held by an operation; their live connectivity is known by hosts.
func (s *Service) PersonalComputers(tx *store.Tx) ([]Personal, error) {
	rows, err := tx.Query(`SELECT id,host,command_holds>0 FROM machines ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Personal
	for rows.Next() {
		var p Personal
		if err := rows.Scan(&p.ID, &p.Host, &p.Busy); err != nil {
			return nil, err
		}
		s.mu.Lock()
		p.Busy = p.Busy || s.leases[p.ID] > 0
		s.mu.Unlock()
		all = append(all, p)
	}
	return all, rows.Err()
}

func (s *Service) RemovePersonal(tx *store.Tx, m id.Machine) (id.Host, error) {
	h, err := s.Host(tx, m)
	if err != nil {
		return "", err
	}
	return h, s.Remove(tx, m)
}
