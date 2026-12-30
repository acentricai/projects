package machines

import (
	"database/sql"
	"errors"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
)

// Sample reads only the local binding, power monitor and Host connection.
// A reservation, setup failure or removal belongs to the lifecycle hooks.
func (s *Service) Sample(tx *store.Tx, m id.Machine) (events.MachineSample, bool, error) {
	sample := events.MachineSample{Machine: m}
	var h id.Host
	err := tx.QueryRow(`SELECT host,token IS NULL,problem FROM machines WHERE id=? AND state='attached'`, m).Scan(&h, &sample.Existing, &sample.Problem)
	if errors.Is(err, sql.ErrNoRows) {
		return events.MachineSample{}, false, nil
	}
	if err != nil {
		return events.MachineSample{}, false, err
	}
	s.mu.RLock()
	sample.PowerProblem = s.powerProblems[m]
	s.mu.RUnlock()
	if host, err := s.hosts.Machine(h); err == nil {
		_, ready := s.hosts.Ready(h)
		sample.Ready = ready && host.Info().Online
	} else {
		sample.Problem = "registration"
	}
	return sample, true, nil
}
