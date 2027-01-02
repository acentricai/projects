package machines

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// Restart records the owner's intent and fences old leases in the same
// transaction that settles running commands. Provider work is asynchronous.
func (s *Service) Restart(tx *store.Tx, m id.Machine, key string) error {
	// Both owner routes identify the same action. Changing the binding
	// cannot turn a replay into a restart of a different Machine.
	req := store.Request{Actor: "owner", Operation: "machines.restart", Key: key, Digest: sha256.Sum256([]byte(m))}
	if _, found, err := store.Replay(tx, req); found || err != nil {
		return err
	}
	r, err := load(tx, m)
	if err != nil {
		return err
	}
	c, err := s.registry.Get(tx, r.Place)
	if err != nil {
		return err
	}
	if c.Service == nil {
		return problem.Offline.Errorf("The computer is offline")
	}
	if _, ok := c.Service.(places.Restarter); !ok {
		return problem.Invalid.Errorf("This place does not support restarting a Machine")
	}
	if r.updating || r.State != Attached || r.Environment == "" {
		return problem.Conflict.Errorf("Machine is not available for restart")
	}
	if r.holds != 0 {
		if s.handlers.Interrupt == nil {
			return problem.Unavailable
		}
		if err := s.handlers.Interrupt(tx, m, Restarting); err != nil {
			return err
		}
	}
	result, err := tx.Exec(`UPDATE machines SET state='restarting',update_target='',update_attempts=0,update_after=0,update_issue='',restart_step='',restart_issue='',generation=generation+1 WHERE id=? AND command_holds=0`, m)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return problem.Conflict
	}
	if err := store.Save(tx, req, string(m)); err != nil {
		return err
	}
	tx.AfterCommit(s.signal)
	return s.log.Touch(tx, events.Machine, string(m))
}

func restartReason(code string) string {
	switch code {
	case "stop_failed":
		return "The place could not complete the disk save. Nothing was forced."
	case "restart_retry":
		return "Waiting for the place to confirm the restart. Core will keep trying."
	case "resume_unconfirmed":
		return "The place resumed the Machine but a fresh start could not be confirmed."
	}
	return ""
}

// No active or idle power operation can race a stop or accidentally resume
// RAM. Drain outside the writer. New leases are blocked by state=restarting.
func (s *Service) restart(r record) {
	if done := s.drainPower(r.ID); done != nil {
		fault.Point("machines/restart/draining")
		<-done
	}
	if s.life.Err() != nil {
		return
	}
	for {
		ctx, cancel := context.WithTimeout(s.life, 90*time.Second)
		next, issue := s.restartStep(ctx, r)
		cancel()
		if s.life.Err() != nil {
			return
		}
		if next == r.restartStep && issue == r.restartIssue && (next != "" || issue == "restart_retry") {
			return
		}
		state := Restarting
		if next == "" && issue != "restart_retry" {
			state = Attached
		}
		err := s.db.Write(s.life, func(tx *store.Tx) error {
			result, err := tx.Exec(`UPDATE machines SET state=?,restart_step=?,restart_issue=? WHERE id=? AND generation=? AND state='restarting'`, state, next, issue, r.ID, r.generation)
			if err != nil {
				return err
			}
			if n, _ := result.RowsAffected(); n != 1 {
				return problem.Conflict
			}
			if state == Attached {
				tx.AfterCommit(func() {
					s.mu.Lock()
					defer s.mu.Unlock()
					delete(s.powerProblems, r.ID)
					delete(s.wakes, r.ID)
					if s.leases[r.ID] > 0 && s.cycles[r.ID] == nil {
						s.beginCycle(r.ID, r.token, r.Environment)
					}
				})
			}
			return s.log.Touch(tx, events.Machine, string(r.ID))
		})
		if err != nil || state == Attached || next == r.restartStep {
			return
		}
		r.restartStep, r.restartIssue = next, issue
	}
}

func (s *Service) restartStep(ctx context.Context, r record) (next, issue string) {
	service, err := s.connection(ctx, r.Place)
	restarter, ok := service.(places.Restarter)
	if err != nil || !ok {
		return r.restartStep, "restart_retry"
	}
	next, err = restarter.Restart(ctx, r.ref(), r.restartStep)
	if next != "" {
		if err != nil {
			return next, "restart_retry"
		}
		return next, ""
	}
	if errors.Is(err, problem.Conflict) {
		return "", "stop_failed"
	}
	s.refreshRoute(ctx, r.ID, r.Environment, r.token)
	if err != nil {
		return "", "resume_unconfirmed"
	}
	return "", ""
}
