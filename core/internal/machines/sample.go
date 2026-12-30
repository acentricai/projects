package machines

import (
	"database/sql"
	"errors"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// Sample reads only the local binding, power monitor and Host connection.
// A reservation, setup failure or removal belongs to the lifecycle hooks.
func (s *Service) Sample(tx *store.Tx, m id.Machine) (events.MachineSample, bool, error) {
	sample := events.MachineSample{Machine: m}
	var h id.Host
	err := tx.QueryRow(`SELECT host,token IS NULL,problem,state='restarting',restart_issue,CASE WHEN token IS NULL THEN 0 ELSE generation END FROM machines WHERE id=? AND state IN ('attached','restarting')`, m).Scan(&h, &sample.Existing, &sample.Problem, &sample.Restarting, &sample.RestartIssue, &sample.RestartGeneration)
	if errors.Is(err, sql.ErrNoRows) {
		return events.MachineSample{}, false, nil
	}
	if err != nil {
		return events.MachineSample{}, false, err
	}
	if sample.Restarting {
		return sample, true, nil
	}
	s.mu.RLock()
	sample.PowerProblem = s.powerProblems[m]
	s.mu.RUnlock()
	if host, err := s.hosts.Machine(h); err == nil {
		_, ready := s.hosts.Ready(h)
		sample.Ready = ready && host.Info().Online
		if !sample.Ready && sample.Problem == "" {
			sample.Problem = s.fault(h)
		}
	} else {
		sample.Problem = "registration"
	}
	return sample, true, nil
}

// Health is a passive, display-safe view. A sleeping sandbox is offline,
// not an outage. Starting/failed setup is tracked separately.
type Health struct {
	State, Reason string
	Restartable   bool
}

func (s *Service) Health(tx *store.Tx, m id.Machine) (Health, error) {
	sample, ok, err := s.Sample(tx, m)
	if err != nil {
		return Health{}, err
	}
	if !ok {
		var state State
		if err := tx.QueryRow(`SELECT state FROM machines WHERE id=? AND state!='removing'`, m).Scan(&state); errors.Is(err, sql.ErrNoRows) {
			return Health{}, problem.NotFound
		} else if err != nil {
			return Health{}, err
		}
		return Health{State: "starting"}, nil
	}
	if sample.Restarting {
		return Health{State: "restarting", Reason: restartReason(sample.RestartIssue)}, nil
	}
	result := Health{State: "offline", Restartable: !sample.Existing}
	if reason := explain(sample.Problem); reason != "" {
		result.State, result.Reason = "not_answering", reason
	} else if sample.Ready {
		result.State = "ready"
	}
	if reason := restartReason(sample.RestartIssue); reason != "" {
		result.Reason = reason
	}
	return result, nil
}

func (s *Service) fault(h id.Host) string {
	if live, ok := s.hosts.(interface {
		Status(id.Host) (hosts.Status, error)
	}); ok {
		st, _ := live.Status(h)
		if explain(st.Problem) != "" {
			return st.Problem
		}
	}
	return ""
}

func explain(code string) string {
	switch code {
	case "host_timeout":
		return "The Host did not answer its connection check."
	case "process_start":
		return "The Host responded but could not start a process in time."
	}
	return ""
}
