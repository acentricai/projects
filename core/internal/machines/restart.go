package machines

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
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
	if _, ok := s.place.(places.Restarter); !ok || r.token == "" {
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
		next, stop, issue, after := s.restartStep(ctx, r)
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
		err := s.db.Write(s.life, func(tx *store.Tx) error {
			result, err := tx.Exec(`UPDATE machines SET state=?,restart_step=?,stop_id=?,restart_issue=?,resume_after=? WHERE id=? AND generation=? AND state='restarting'`, state, next, stop, issue, after, r.ID, r.generation)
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
		r.restartStep, r.stopID, r.restartIssue, r.resumeAfter = next, stop, issue, after
	}
}

// Keep the previous release's four columns readable in both directions until
// the schema stores the place's step verbatim. The first call gets no step.
func (s *Service) restartStep(ctx context.Context, r record) (next, stop, issue string, after int64) {
	type checkpoint struct {
		Step, Stop  string
		After       int64
		Unconfirmed bool
	}
	step := r.restartStep
	switch step {
	case "inspect":
		step = ""
	case "stop", "wait", "resume", "verify":
		data, _ := json.Marshal(checkpoint{r.restartStep, r.stopID, r.resumeAfter, r.restartIssue == "resume_unconfirmed"})
		step = string(data)
	}
	out, err := s.place.(places.Restarter).Restart(ctx, r.ref(), step)
	if out == "" {
		if errors.Is(err, problem.Conflict) {
			return "", "", "stop_failed", 0
		}
		s.refreshRoute(ctx, r.ID, r.Environment, r.token)
		if err != nil {
			issue = "resume_unconfirmed"
		}
		return "", "", issue, 0
	}
	var c checkpoint
	if json.Unmarshal([]byte(out), &c) != nil || c.Step == "" {
		c = checkpoint{Step: out}
	}
	if c.Unconfirmed {
		issue = "resume_unconfirmed"
	} else if err != nil {
		issue = "restart_retry"
	}
	return c.Step, c.Stop, issue, c.After
}
