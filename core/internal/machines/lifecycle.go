package machines

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// Handlers run in the transaction changing the Machine, except Commands
// and Installer which perform the external work between checkpoints.
type Handlers struct {
	Templates       TemplateHandlers
	Interrupt       func(*store.Tx, id.Machine) error
	Prepare         func(*store.Tx, id.Machine) error
	Finished        func(*store.Tx, id.Machine) error
	Failed          func(*store.Tx, id.Machine, string) error
	Setup           func(*store.Tx, id.Machine) (string, error)
	Template        func(*store.Tx, id.Machine, id.Project) (string, error)
	ReleaseTemplate func(*store.Tx, id.Machine) error
	Commands        SetupRunner
	Installer       Installer
}

// Start restores durable leases before command reconciliation can release
// any of them. Neither recovery nor starting Core requires a working provider.
func (s *Service) Start(ctx context.Context, h Handlers) error {
	if h.Template == nil {
		h.Template = activeTemplate
	}
	s.handlers = h
	// A missing or damaged release must not disable existing Hosts.
	if h.Installer != nil {
		if v, err := h.Installer.Release(""); err == nil {
			s.bundled = v
		}
	}
	s.life, s.cancel = context.WithCancel(ctx)
	err := s.db.Read(ctx, func(tx *store.Tx) error {
		rows, err := tx.Query(`SELECT id,token,environment,command_holds FROM machines WHERE token IS NOT NULL AND command_holds>0`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m id.Machine
			var token, env string
			var holds int
			if err := rows.Scan(&m, &token, &env, &holds); err != nil {
				return err
			}
			s.mu.Lock()
			s.holdLocked(m, token, env)
			s.leases[m] = holds
			s.mu.Unlock()
		}
		return rows.Err()
	})
	if err != nil {
		s.Close()
		return err
	}
	s.workers.Go(s.run)
	if h.Templates.Project != nil {
		s.workers.Go(s.serveTemplates)
	}
	return nil
}

func (s *Service) Close() { s.cancel(); s.workers.Wait() }

func (s *Service) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// One worker per Machine. Requests only commit an intent and signal this
// scanner. The periodic pass also retries failed commits and cleanup.
func (s *Service) run() {
	// A saved setup command can outlive a Core upgrade. Its observer
	// must not prevent an incompatible Host from being replaced.
	type work struct {
		id     id.Machine
		update bool
	}
	active := map[work]bool{}
	done := make(chan work)
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	s.signal()
	for {
		select {
		case <-s.life.Done():
			return
		case m := <-done:
			delete(active, m)
			continue
		case <-tick.C:
		case <-s.wake:
		}
		var pending []work
		err := s.db.Read(s.life, func(tx *store.Tx) error {
			rows, err := tx.Query(`SELECT id,0,'',0 FROM machines WHERE state IN ('removing','restarting') OR (state IN ('provisioning','setting_up') AND problem='')
 UNION ALL SELECT id,1,host,updating OR update_issue='installation' FROM machines WHERE token IS NOT NULL AND state IN ('attached','setting_up') AND
 (updating OR (? !='' AND version!=? AND (update_target!=? OR (update_attempts<? AND update_after<=?))))`, s.bundled, s.bundled, s.bundled, maxUpdates, time.Now().UnixMilli())
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var m work
				var host id.Host
				var recovering bool
				if err := rows.Scan(&m.id, &m.update, &host, &recovering); err != nil {
					return err
				}
				if !active[m] && (!m.update || recovering || s.needsUpdate(host)) {
					pending = append(pending, m)
				}
			}
			return rows.Err()
		})
		if err != nil {
			continue
		}
		for _, m := range pending {
			active[m] = true
			s.workers.Go(func() {
				if m.update {
					s.update(m.id)
				} else {
					s.resume(m.id)
				}
				select {
				case done <- m:
				case <-s.life.Done():
				}
			})
		}
	}
}

func (s *Service) resume(m id.Machine) {
	r, err := s.read(s.life, m)
	if err != nil {
		return
	}
	if r.State == Restarting {
		s.restart(r)
		return
	}
	if r.State == Removing {
		s.cleanup(r)
		return
	}
	if r.Problem != "" {
		return
	}
	if r.State == Provisioning {
		ctx, cancel := context.WithTimeout(s.life, 6*time.Minute)
		reason := s.prepare(ctx, &r)
		cancel()
		if s.life.Err() != nil {
			return
		}
		if reason != "" {
			s.settle(r, reason)
			return
		}
		if r.token == "" && r.script == "" {
			s.settle(r, "")
			return
		}
		if err := s.db.Write(s.life, func(tx *store.Tx) error { return s.beginSetup(tx, &r) }); err != nil {
			return
		}
	}
	if r.State == SettingUp {
		s.runSetup(r)
	}
}

func (s *Service) settle(r record, reason string) {
	if s.life.Err() != nil {
		return
	}
	r.Problem = reason
	if reason == "" {
		r.State, r.preexisting, r.script = Attached, false, ""
	}
	fault.Point("machines/settle/before-commit")
	// A failed commit leaves the same intent (and setup command) to recover.
	_ = s.db.Write(s.life, func(tx *store.Tx) error {
		if err := s.save(tx, r); err != nil {
			return err
		}
		if reason != "" && s.handlers.Failed != nil {
			return s.handlers.Failed(tx, r.ID, reason)
		}
		if reason == "" && s.handlers.Finished != nil {
			return s.handlers.Finished(tx, r.ID)
		}
		return nil
	})
}

// OperatorPrepare gates a manual retry on an assigned Machine. Only the
// project workflow can identify a Manager and mark it pending atomically.
func (s *Service) OperatorPrepare(tx *store.Tx, m id.Machine) error {
	project, err := s.Project(tx, m)
	if err != nil || project == "" {
		return err
	}
	if s.handlers.Prepare == nil {
		return problem.Conflict.Errorf("Machine belongs to a project")
	}
	return s.handlers.Prepare(tx, m)
}

// Provision is idempotent even for an attached but sleeping Machine. A
// failed script requires RetrySetup with its observed attempt instead.
func (s *Service) Provision(tx *store.Tx, m id.Machine) error {
	r, err := load(tx, m)
	if err != nil {
		return err
	}
	if r.State == Removing || r.State == SettingUp && r.Problem != "" {
		return problem.Conflict
	}
	if r.State != Reserved && r.Problem == "" {
		return nil
	}
	if _, err := tx.Exec(`UPDATE machines SET state='provisioning',problem='',generation=generation+1 WHERE id=?`, m); err != nil {
		return err
	}
	tx.AfterCommit(s.signal)
	return s.log.Touch(tx, events.Machine, string(m))
}

// Ready means provisioning finished, not that the Host is currently online.
func (s *Service) Ready(tx *store.Tx, m id.Machine) (bool, error) {
	var state State
	var reason string
	err := tx.QueryRow(`SELECT state,problem FROM machines WHERE id=?`, m).Scan(&state, &reason)
	if errors.Is(err, sql.ErrNoRows) {
		return false, problem.NotFound
	}
	if err != nil {
		return false, err
	}
	if state == Removing || reason != "" {
		return false, problem.Unavailable.Errorf("Machine provisioning failed")
	}
	return state == Attached, nil
}

func (s *Service) WaitReady(ctx context.Context, m id.Machine) error {
	for {
		next := s.log.Next()
		var ready bool
		err := s.db.Read(ctx, func(tx *store.Tx) error { var err error; ready, err = s.Ready(tx, m); return err })
		if err != nil || ready {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-next:
		}
	}
}

func (s *Service) Remove(tx *store.Tx, m id.Machine) error {
	return s.remove(tx, m, "")
}

// RemoveSandbox deletes a project's own sandbox and the commands on it. It
// must not affect a personal computer or a Machine assigned elsewhere.
func (s *Service) RemoveSandbox(tx *store.Tx, m id.Machine, p id.Project) error {
	if p == "" {
		return problem.Invalid
	}
	return s.remove(tx, m, p)
}

func (s *Service) remove(tx *store.Tx, m id.Machine, project id.Project) error {
	r, err := load(tx, m)
	if errors.Is(err, problem.NotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if r.State == Removing {
		return nil
	}
	if r.updating || r.State == Restarting || (r.State == SettingUp || r.State == Provisioning) && r.Problem == "" {
		return problem.Conflict.Errorf("a Machine is being set up, updated or restarted")
	}
	if project == "" {
		if s.busy(m) || r.holds > 0 {
			return problem.Conflict.Errorf("Machine is in use")
		}
	} else {
		if r.token == "" || r.Project != project {
			return problem.Conflict.Errorf("the sandbox is not assigned to this project")
		}
		// These leases end after commit. Changing the generation now prevents
		// any older lease from starting a command in the meantime.
		if r.holds > 0 {
			if s.handlers.Interrupt == nil {
				return problem.Unavailable
			}
			if err := s.handlers.Interrupt(tx, m); err != nil {
				return err
			}
			var holds int
			if err := tx.QueryRow(`SELECT command_holds FROM machines WHERE id=?`, m).Scan(&holds); err != nil {
				return err
			}
			if holds != 0 {
				return problem.Conflict.Errorf("a command is still running in a sandbox")
			}
		}
	}
	if r.State == Reserved || r.preexisting && r.token == "" {
		_, err = tx.Exec(`DELETE FROM machines WHERE id=?`, m)
	} else {
		_, err = tx.Exec(`UPDATE machines SET state='removing',generation=generation+1 WHERE id=?`, m)
		tx.AfterCommit(s.signal)
	}
	if err != nil {
		return err
	}
	return s.log.Touch(tx, events.Machine, string(m))
}

func (s *Service) cleanup(r record) {
	if done := s.drainPower(r.ID); done != nil {
		<-done
	}
	ctx, cancel := context.WithTimeout(s.life, 6*time.Minute)
	defer cancel()
	if r.Host != "" && !r.preexisting {
		if s.handlers.Installer == nil || s.handlers.Installer.Revoke(ctx, r.Host) != nil {
			return
		}
	}
	if r.token != "" && r.started != 0 {
		if s.boat.Delete(ctx, r.Environment, r.token, time.UnixMilli(r.started)) != nil {
			return
		}
	}
	fault.Point("machines/remove/after-delete")
	_ = s.db.Write(ctx, func(tx *store.Tx) error {
		if r.snapshot != "" && s.handlers.ReleaseTemplate != nil {
			if err := s.handlers.ReleaseTemplate(tx, r.ID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM machines WHERE id=? AND generation=? AND state='removing'`, r.ID, r.generation); err != nil {
			return err
		}
		tx.AfterCommit(func() { s.mu.Lock(); delete(s.powerProblems, r.ID); s.mu.Unlock() })
		return s.log.Touch(tx, events.Machine, string(r.ID))
	})
}
