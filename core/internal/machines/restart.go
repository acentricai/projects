package machines

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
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
	if r.token == "" {
		return problem.Invalid.Errorf("Only Boat sandboxes can be restarted")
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
	result, err := tx.Exec(`UPDATE machines SET state='restarting',update_target='',update_attempts=0,update_after=0,update_issue='',restart_step='inspect',stop_id='',restart_issue='',generation=generation+1 WHERE id=? AND command_holds=0`, m)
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
		return "Boat could not complete the disk save. Nothing was forced."
	case "restart_retry":
		return "Waiting for Boat to confirm the restart. Core will keep trying."
	case "resume_unconfirmed":
		return "Boat resumed the sandbox but a fresh start could not be confirmed."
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
		next, stop, issue := s.restartStep(ctx, r)
		cancel()
		if s.life.Err() != nil {
			return
		}
		if next == r.restartStep && stop == r.stopID && issue == r.restartIssue {
			return
		}
		state := Restarting
		if next == "" {
			state = Attached
		}
		// An accepted resume is asynchronous. A stale archived view is not
		// a reason to submit it again on the next poll (or Core restart).
		if next == "verify" && r.restartStep != "verify" {
			r.resumeAfter = time.Now().Add(2 * time.Minute).UnixMilli()
		}
		err := s.db.Write(s.life, func(tx *store.Tx) error {
			result, err := tx.Exec(`UPDATE machines SET state=?,restart_step=?,stop_id=?,restart_issue=?,resume_after=? WHERE id=? AND generation=? AND state='restarting'`, state, next, stop, issue, r.resumeAfter, r.ID, r.generation)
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
		r.restartStep, r.stopID, r.restartIssue = next, stop, issue
	}
}

// Checkpoint the old operation ID before submitting. If Core loses the
// reply, the new ID on the sandbox identifies the same operation, even if
// it has already failed. Once ready to resume, never go back to stop.
func (s *Service) restartStep(ctx context.Context, r record) (next, stop, issue string) {
	retry := func(err error) (string, string, string) {
		if (r.restartStep == "inspect" || r.restartStep == "stop") && (errors.Is(err, link.ErrNotFound) || errors.Is(err, link.ErrDenied) || errors.Is(err, link.ErrConflict)) {
			return "", "", "stop_failed"
		}
		return r.restartStep, r.stopID, "restart_retry"
	}
	st, err := s.boat.Inspect(ctx, r.Environment, r.token)
	if err != nil {
		return retry(err)
	}
	op := st.Stop
	switch r.restartStep {
	case "inspect":
		if op.ID != "" && (op.Status == "pending" || op.Status == "failing" || st.State == "asleep" && op.Status == "completed") {
			return "wait", op.ID, ""
		}
		return "stop", op.ID, ""
	case "stop":
		if op.ID == r.stopID || op.ID == "" {
			fault.Point("machines/restart/before-stop")
			op, err = s.boat.Stop(ctx, r.Environment, r.token)
			fault.Point("machines/restart/after-stop")
			if err != nil {
				return retry(err)
			}
		}
		return "wait", op.ID, ""
	case "wait":
		if op.ID == "" {
			return retry(link.ErrUnavailable)
		}
		if op.ID != r.stopID || op.Forced || op.Status == "failed" || op.Status == "superseded" {
			return "", "", "stop_failed"
		}
		if op.Status == "completed" && st.State == "asleep" {
			return "resume", op.ID, ""
		}
		return "wait", op.ID, ""
	case "resume":
		if st.State == "awake" {
			return "", "", "resume_unconfirmed"
		}
		if st.State != "asleep" {
			return "resume", r.stopID, ""
		}
		fault.Point("machines/restart/before-resume")
		fresh, err := s.boat.FreshResume(ctx, r.Environment, r.token)
		fault.Point("machines/restart/after-resume")
		if err != nil {
			return retry(err)
		}
		if !fresh {
			return "verify", r.stopID, "resume_unconfirmed"
		}
		return "verify", r.stopID, ""
	case "verify":
		if r.restartIssue == "resume_unconfirmed" {
			issue = r.restartIssue
		}
		if st.State == "awake" {
			s.refreshRoute(ctx, r.ID, r.Environment, r.token)
			return "", "", issue
		}
		if st.State == "asleep" && time.Now().UnixMilli() >= r.resumeAfter {
			return "resume", r.stopID, ""
		}
		return "verify", r.stopID, issue
	}
	return retry(link.ErrUnavailable)
}
