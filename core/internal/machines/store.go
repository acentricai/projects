package machines

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

type State string

const (
	Reserved     State = "reserved"
	Provisioning State = "provisioning"
	SettingUp    State = "setting_up"
	Attached     State = "attached"
	Restarting   State = "restarting"
	Removing     State = "removing"
)

// Spec selects an enrolled Host or a new Machine at a place. A folder
// uses the program already provided there, not a Core bundle.
type Spec struct {
	Place          id.Place
	Folder         string
	Host           id.Host
	Project        id.Project
	Size           string
	SetupScript    string
	SetupTimeoutMS int64
}

type SetupStatus struct {
	Attempt  int
	State    string
	Command  id.Command
	Reason   string
	ExitCode *int
}

type Status struct {
	ID                          id.Machine
	Place                       id.Place
	Host                        id.Host
	Project                     id.Project
	State                       State
	Problem                     string
	Created                     time.Time
	Size, Version, Environment  string
	Folder                      string
	Setup                       SetupStatus
	Active                      int
	PowerProblem, Online, Ready bool
}

// The endpoint, token and setup inputs must never enter Status.
type record struct {
	updating                  bool
	updateTarget, updateIssue string
	updateAttempts            int
	updateAfter               int64
	Status
	generation                        int64
	token, snapshot, script, setupKey string
	restartStep, restartIssue         string
	timeoutMS, started                int64
	preexisting                       bool
	holds                             int
}

// Only a new Machine without a folder takes Core's Host and system setup.
func (r record) usesBundle() bool { return r.token != "" && r.Folder == "" }

// Reserve snapshots the setup and options. No network or provider work.
func (s *Service) Reserve(tx *store.Tx, q Spec) (id.Machine, error) {
	if err := validateSetup(q.SetupScript, q.SetupTimeoutMS); err != nil {
		return "", err
	}
	var token string
	m := id.New[id.Machine]()
	var err error
	if q.Host != "" {
		if q.Size != "" || q.Folder != "" || q.Place != "" {
			return "", problem.Invalid.Errorf("choose an enrolled Host or a new Machine")
		}
		ok, err := hosts.Registered(tx, q.Host)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", problem.NotFound.Errorf("no such Host")
		}
		q.Place, err = s.registry.Enroll(tx, m, q.Host)
		if err != nil {
			return "", err
		}
	} else {
		if q.Place == "" {
			q.Place, err = s.registry.EnsureFirst(tx)
			if err != nil {
				return "", err
			}
		}
		if q.Folder != "" {
			c, err := s.Place(tx, q.Place)
			if err != nil {
				return "", err
			}
			if c.Kind != "computer" || c.Machine != "" || q.Size != "" {
				return "", problem.Invalid.Errorf("choose a folder on a computer or a sandbox size")
			}
		} else if q.Size, err = s.Size(tx, q.Place, q.Size); err != nil {
			return "", err
		}
		token = rand.Text()
	}
	var hostname string
	if q.Project != "" {
		hostname = newHostname()
	}
	r, err := tx.Exec(`INSERT INTO machines(id,place,folder,host,state,project,hostname,token,size,preexisting,script,timeout_ms)
 VALUES(?,?,?,nullif(?,''),'reserved',?,nullif(?,''),nullif(?,''),?,?,?,?) ON CONFLICT DO NOTHING`, m, q.Place, q.Folder, q.Host, q.Project, hostname, token, q.Size, q.Host != "", q.SetupScript, q.SetupTimeoutMS)
	if err != nil {
		return "", err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return "", problem.Conflict.Errorf("Machine binding already in use")
	}
	return m, s.log.Touch(tx, events.Machine, string(m))
}

func load(tx *store.Tx, m id.Machine) (record, error) {
	r := record{Status: Status{ID: m}}
	var created int64
	err := tx.QueryRow(`SELECT place,folder,coalesce(host,''),state,problem,project,created,size,version,coalesce(environment,''),generation,coalesce(token,''),snapshot,script,timeout_ms,started,preexisting,command_holds,
 attempt,coalesce(setup_key,''),coalesce(setup_command,''),setup_state,reason,exit_code,restart_step,restart_issue,updating,update_target,update_attempts,update_after,update_issue FROM machines WHERE id=?`, m).Scan(&r.Place, &r.Folder, &r.Host, &r.State, &r.Problem, &r.Project, &created, &r.Size, &r.Version, &r.Environment, &r.generation, &r.token, &r.snapshot, &r.script, &r.timeoutMS, &r.started, &r.preexisting, &r.holds, &r.Setup.Attempt, &r.setupKey, &r.Setup.Command, &r.Setup.State, &r.Setup.Reason, &r.Setup.ExitCode, &r.restartStep, &r.restartIssue, &r.updating, &r.updateTarget, &r.updateAttempts, &r.updateAfter, &r.updateIssue)
	if errors.Is(err, sql.ErrNoRows) {
		return record{}, problem.NotFound.Errorf("no such Machine")
	}
	r.Created = time.UnixMilli(created).UTC()
	return r, err
}

// Only the lifecycle worker saves a record. Network edits, assignments,
// command IDs and power holds have independent writers and are never replaced.
func (s *Service) save(tx *store.Tx, r record) error {
	result, err := tx.Exec(`UPDATE machines SET host=nullif(?,''),state=?,problem=?,version=CASE WHEN state='provisioning' THEN ? ELSE version END,environment=nullif(?,''),snapshot=?,script=?,started=?,preexisting=?,
 setup_state=?,reason=?,exit_code=? WHERE id=? AND generation=?`, r.Host, r.State, r.Problem, r.Version, r.Environment, r.snapshot, r.script, r.started, r.preexisting, r.Setup.State, r.Setup.Reason, r.Setup.ExitCode, r.ID, r.generation)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return problem.Conflict.Errorf("stale Machine operation")
	}
	return s.log.Touch(tx, events.Machine, string(r.ID))
}

func (s *Service) read(ctx context.Context, m id.Machine) (r record, err error) {
	err = s.db.Read(ctx, func(tx *store.Tx) error { var err error; r, err = load(tx, m); return err })
	return r, err
}

// Status never wakes a sandbox or performs a remote inspection.
func (s *Service) Status(ctx context.Context, m id.Machine) (Status, error) {
	r, err := s.read(ctx, m)
	if err != nil {
		return Status{}, err
	}
	st := r.Status
	s.mu.Lock()
	st.Active = s.leases[m]
	st.PowerProblem = s.powerProblems[m]
	s.mu.Unlock()
	if r.token == "" {
		st.Active += r.holds
	}
	if st.Host != "" {
		if machine, err := s.hosts.Machine(st.Host); err == nil {
			st.Online = machine.Info().Online
			_, ready := s.hosts.Ready(st.Host)
			st.Ready = !r.updating && st.State == Attached && st.Online && ready
			if st.State == Attached && !st.Ready && st.Problem == "" {
				live := s.hostStatus(st.Host)
				if r.token != "" && !st.Online {
					live.Problem, _ = s.sandboxProblem(m, live, st.Active > 0, st.PowerProblem)
				}
				if explain(live.Problem) != "" {
					st.Problem = live.Problem
				}
			}
		} else if st.State == Attached {
			st.Problem = "registration"
		}
	}
	if st.Problem == "" {
		st.Problem = r.restartIssue
	}
	return st, nil
}

func (s *Service) List(ctx context.Context) ([]Status, error) {
	var ids []id.Machine
	err := s.db.Read(ctx, func(tx *store.Tx) error {
		rows, err := tx.Query(`SELECT id FROM machines ORDER BY id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m id.Machine
			if err := rows.Scan(&m); err != nil {
				return err
			}
			ids = append(ids, m)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	var out []Status
	for _, m := range ids {
		st, err := s.Status(ctx, m)
		if errors.Is(err, problem.NotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}
