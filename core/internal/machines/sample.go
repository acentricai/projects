package machines

import (
	"database/sql"
	"errors"
	"time"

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
	held := s.leases[m] > 0
	s.mu.RUnlock()
	if host, err := s.hosts.Machine(h); err == nil {
		_, ready := s.hosts.Ready(h)
		online := host.Info().Online
		sample.Ready = ready && online
		if !sample.Ready && sample.Problem == "" {
			sample.Problem = s.fault(h)
		}
		// No Boat request. Sleep is allowed only for a managed Machine with
		// no active hold. Never disguise a known outage as normal inactivity.
		sample.Idle = !sample.Existing && !online && !held && !sample.PowerProblem && sample.Problem == "" && sample.RestartIssue == ""
	} else {
		sample.Problem = "registration"
	}
	return sample, true, nil
}

// Health is a passive, display-safe view. A sleeping sandbox is offline,
// not an outage. Starting/failed setup is tracked separately.
type Health struct {
	State, Reason     string
	Restartable, Idle bool
	Since             time.Time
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
	result := health(sample)
	s.mu.RLock()
	previous := s.observed[m]
	s.mu.RUnlock()
	if previous.State == result.State && previous.Idle == result.Idle {
		result.Since = previous.Since
	}
	return result, nil
}

// ObserveHealth uses the same samples as member changes. A first observation
// (including after a Core restart) says nothing about when that state began.
func (s *Service) ObserveHealth(tx *store.Tx, samples []events.MachineSample) {
	now := time.Now().UTC()
	next := make(map[id.Machine]Health, len(samples))
	s.mu.RLock()
	for _, sample := range samples {
		current := health(sample)
		if old, ok := s.observed[sample.Machine]; ok {
			current.Since = old.Since
			if current.State != old.State || current.Idle != old.Idle {
				current.Since = now
			}
		}
		next[sample.Machine] = current
	}
	s.mu.RUnlock()
	tx.AfterCommit(func() { s.mu.Lock(); s.observed = next; s.mu.Unlock() })
}

func health(sample events.MachineSample) Health {
	if sample.Restarting {
		return Health{State: "restarting", Reason: restartReason(sample.RestartIssue)}
	}
	result := Health{State: "offline", Restartable: !sample.Existing, Idle: sample.Idle}
	if reason := explain(sample.Problem); reason != "" {
		result.State, result.Reason = "not_answering", reason
	} else if sample.Ready {
		result.State = "ready"
	}
	if reason := restartReason(sample.RestartIssue); reason != "" {
		result.Reason = reason
	}
	return result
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
