package machines

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

const maxUpdates = 3

// Sample reads only the local binding, power monitor and Host connection.
// A reservation, setup failure or removal belongs to the lifecycle hooks.
func (s *Service) Sample(tx *store.Tx, m id.Machine) (events.MachineSample, bool, error) {
	sample := events.MachineSample{Machine: m}
	var h id.Host
	var target, issue string
	var attempts int
	err := tx.QueryRow(`SELECT updating,update_target,update_attempts,update_issue,host,token IS NULL,problem,state='restarting',restart_issue,CASE WHEN token IS NULL THEN 0 ELSE generation END FROM machines WHERE id=? AND state IN ('attached','restarting')`, m).Scan(&sample.Updating, &target, &attempts, &issue, &h, &sample.Existing, &sample.Problem, &sample.Restarting, &sample.RestartIssue, &sample.RestartGeneration)
	if errors.Is(err, sql.ErrNoRows) {
		return events.MachineSample{}, false, nil
	}
	if err != nil {
		return events.MachineSample{}, false, err
	}
	if sample.Restarting || sample.Updating {
		return sample, true, nil
	}
	s.mu.RLock()
	powerProblem := s.powerProblems[m]
	held := s.leases[m] > 0
	s.mu.RUnlock()
	s.finishSample(&sample, h, target, attempts, issue, powerProblem, held)
	return sample, true, nil
}

// Samples reads local status for each attached or restarting Machine in one query.
func (s *Service) Samples(tx *store.Tx, ids []id.Machine) (map[id.Machine]events.MachineSample, error) {
	out := make(map[id.Machine]events.MachineSample, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	seen := make(map[id.Machine]struct{}, len(ids))
	unique := make([]id.Machine, 0, len(ids))
	for _, m := range ids {
		if _, ok := seen[m]; !ok {
			seen[m] = struct{}{}
			unique = append(unique, m)
		}
	}
	list, err := json.Marshal(unique)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(`SELECT m.id, m.updating, m.update_target, m.update_attempts, m.update_issue, m.host, m.token IS NULL, m.problem, m.state='restarting', m.restart_issue, CASE WHEN m.token IS NULL THEN 0 ELSE m.generation END
 FROM json_each(?) given JOIN machines m ON m.id = given.value WHERE m.state IN ('attached','restarting')`, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type row struct {
		sample       events.MachineSample
		host         id.Host
		target       string
		attempts     int
		issue        string
		powerProblem bool
		held         bool
	}
	scanned := make([]row, 0, len(unique))
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.sample.Machine, &r.sample.Updating, &r.target, &r.attempts, &r.issue, &r.host, &r.sample.Existing, &r.sample.Problem, &r.sample.Restarting, &r.sample.RestartIssue, &r.sample.RestartGeneration); err != nil {
			return nil, err
		}
		scanned = append(scanned, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	s.mu.RLock()
	for i := range scanned {
		r := &scanned[i]
		r.powerProblem = s.powerProblems[r.sample.Machine]
		r.held = s.leases[r.sample.Machine] > 0
	}
	s.mu.RUnlock()

	for i := range scanned {
		r := &scanned[i]
		if !r.sample.Restarting && !r.sample.Updating {
			s.finishSample(&r.sample, r.host, r.target, r.attempts, r.issue, r.powerProblem, r.held)
		}
		out[r.sample.Machine] = r.sample
	}
	return out, nil
}

func (s *Service) finishSample(sample *events.MachineSample, h id.Host, target string, attempts int, issue string, powerProblem, held bool) {
	sample.PowerProblem = powerProblem
	if host, err := s.hosts.Machine(h); err == nil {
		_, ready := s.hosts.Ready(h)
		online := host.Info().Online
		sample.Ready = ready && online
		st := s.hostStatus(h)
		if !sample.Existing && target == s.bundled && issue != "" {
			switch issue {
			case "inspect":
				sample.UpdateReason = "Core could not check for open terminals."
			case "power", "channel":
				sample.UpdateReason = "Core could not reach the sandbox through Boat."
			default:
				sample.UpdateReason = "Core could not confirm installation of the new Host."
			}
			if attempts >= maxUpdates {
				sample.UpdateReason += " Restart the sandbox to try the update again."
			} else {
				sample.UpdateReason += " Core will retry the update automatically."
			}
		} else if sample.Existing {
			sample.UpdateReason = s.PersonalUpdate(st)
		} else if st.Problem == hosts.Outdated {
			sample.UpdateReason = "This Machine needs a newer Host to connect."
		}
		if !sample.Existing && !online {
			st.Problem, held = s.sandboxProblem(sample.Machine, st, held, powerProblem)
		}
		if !sample.Ready && sample.Problem == "" && (explain(st.Problem) != "" || st.Problem == hosts.Outdated) {
			sample.Problem = st.Problem
		}
		// No Boat request. Sleep is allowed only for a managed Machine with
		// no active hold. Never disguise a known outage as normal inactivity.
		sample.Idle = !sample.Existing && !online && !held && !sample.PowerProblem && sample.Problem == "" && sample.RestartIssue == "" && sample.UpdateReason == ""
	} else {
		sample.Problem = "registration"
	}
}

// Health is a passive, display-safe view. A sleeping sandbox is offline,
// not an outage. Starting/failed setup is tracked separately.
type Health struct {
	Place             id.Place
	Folder            string
	State, Reason     string
	Restartable, Idle bool
	Since             time.Time
}

func (s *Service) Health(tx *store.Tx, m id.Machine) (Health, error) {
	all, err := s.Healths(tx, []id.Machine{m})
	if err != nil {
		return Health{}, err
	}
	h, ok := all[m]
	if !ok {
		return Health{}, problem.NotFound
	}
	return h, nil
}

// Healths returns the passive health view for each existing non-removing Machine.
// Missing or removing Machines are omitted from the map.
func (s *Service) Healths(tx *store.Tx, ids []id.Machine) (map[id.Machine]Health, error) {
	out := make(map[id.Machine]Health, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	seen := make(map[id.Machine]struct{}, len(ids))
	unique := make([]id.Machine, 0, len(ids))
	for _, m := range ids {
		if _, ok := seen[m]; !ok {
			seen[m] = struct{}{}
			unique = append(unique, m)
		}
	}
	list, err := json.Marshal(unique)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(`SELECT m.id, m.state, m.place, m.folder, m.updating, m.update_target, m.update_attempts, m.update_issue, coalesce(m.host, ''), m.token IS NULL, m.problem, m.restart_issue, CASE WHEN m.token IS NULL THEN 0 ELSE m.generation END
 FROM json_each(?) given JOIN machines m ON m.id = given.value WHERE m.state != 'removing'`, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type row struct {
		id           id.Machine
		state        State
		place        id.Place
		folder       string
		sample       events.MachineSample
		host         id.Host
		target       string
		attempts     int
		issue        string
		powerProblem bool
		held         bool
		previous     Health
	}
	scanned := make([]row, 0, len(unique))
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.state, &r.place, &r.folder, &r.sample.Updating, &r.target, &r.attempts, &r.issue, &r.host,
			&r.sample.Existing, &r.sample.Problem, &r.sample.RestartIssue, &r.sample.RestartGeneration); err != nil {
			return nil, err
		}
		r.sample.Machine = r.id
		scanned = append(scanned, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	s.mu.RLock()
	for i := range scanned {
		r := &scanned[i]
		r.powerProblem = s.powerProblems[r.id]
		r.held = s.leases[r.id] > 0
		r.previous = s.observed[r.id]
	}
	s.mu.RUnlock()

	for i := range scanned {
		r := &scanned[i]
		if r.state != Attached && r.state != Restarting {
			out[r.id] = Health{State: "starting", Place: r.place, Folder: r.folder}
			continue
		}
		r.sample.Restarting = r.state == Restarting
		if !r.sample.Restarting && !r.sample.Updating {
			s.finishSample(&r.sample, r.host, r.target, r.attempts, r.issue, r.powerProblem, r.held)
		}
		result := health(r.sample)
		result.Place, result.Folder = r.place, r.folder
		if r.previous.State == result.State && r.previous.Idle == result.Idle {
			result.Since = r.previous.Since
		}
		out[r.id] = result
	}
	return out, nil
}

// ObserveHealth uses the same samples as member changes. A first observation
// (including after a Core restart) says nothing about when that state began.
func (s *Service) ObserveHealth(tx *store.Tx, samples []events.MachineSample) {
	copied := append([]events.MachineSample(nil), samples...)
	tx.AfterCommit(func() { s.RecordHealth(copied) })
}

// RecordHealth updates the in-memory health timestamps after a committed or
// steady read sample. When no Machine's state or idle flag changed, it avoids
// allocating or taking the write lock.
func (s *Service) RecordHealth(samples []events.MachineSample) {
	s.mu.RLock()
	unchanged := len(s.observed) == len(samples)
	if unchanged {
		for _, sample := range samples {
			old, ok := s.observed[sample.Machine]
			if !ok {
				unchanged = false
				break
			}
			current := health(sample)
			if current.State != old.State || current.Idle != old.Idle {
				unchanged = false
				break
			}
		}
	}
	s.mu.RUnlock()
	if unchanged {
		return
	}
	now := time.Now().UTC()
	s.mu.Lock()
	next := make(map[id.Machine]Health, len(samples))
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
	s.observed = next
	s.mu.Unlock()
}

func health(sample events.MachineSample) Health {
	if sample.Restarting {
		return Health{State: "restarting", Reason: restartReason(sample.RestartIssue)}
	}
	if sample.Updating {
		return Health{State: "updating", Reason: "Installing a newer Host."}
	}
	result := Health{State: "offline", Restartable: !sample.Existing, Idle: sample.Idle}
	if reason := explain(sample.Problem); reason != "" {
		result.State, result.Reason = "not_answering", reason
	} else if sample.UpdateReason != "" {
		result.State, result.Reason = "update_needed", sample.UpdateReason
	} else if sample.Ready {
		result.State = "ready"
	}
	if reason := restartReason(sample.RestartIssue); reason != "" {
		result.Reason = reason
	}
	return result
}

// PersonalUpdate is read-only. Only the owner can replace a personal Host;
// reinstalling in place preserves the original binding and command files.
func (s *Service) PersonalUpdate(st hosts.Status) string {
	if st.Problem == hosts.Outdated {
		return "This Host is too old to connect. Run the install command again on this computer."
	}
	if hosts.Newer(s.bundled, st.Version) {
		return "A newer Host is available. Run the install command again on this computer."
	}
	return ""
}

func (s *Service) hostStatus(h id.Host) hosts.Status {
	if live, ok := s.hosts.(interface {
		Status(id.Host) (hosts.Status, error)
	}); ok {
		st, _ := live.Status(h)
		return st
	}
	return hosts.Status{}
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

// A frozen connection is expected when Boat archives an unused sandbox.
// A lease waiting on that same generation isn't a live outage, but a
// failed wake must stay visible even after the last waiter has left.
func (s *Service) sandboxProblem(m id.Machine, st hosts.Status, held, powerProblem bool) (string, bool) {
	if st.Problem != "host_timeout" {
		return st.Problem, held
	}
	s.mu.RLock()
	attempt, seen := s.wakes[m]
	s.mu.RUnlock()
	if seen && attempt.generation == st.Generation {
		held = attempt.failed
	}
	if !held && !powerProblem {
		return "", false
	}
	return st.Problem, held
}
