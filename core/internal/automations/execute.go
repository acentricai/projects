package automations

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// One dispatcher per Core. In-memory membership only prevents redundant
// waiters. The database controls admission and the right to dispatch.
const dispatchRetry = time.Second

func (s *Service) Run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { s.schedule(ctx) })
	recheck := make(chan struct{}, 1)
	var retryAt time.Time
	var watching sync.Map
	for ctx.Err() == nil {
		ids, err := s.outstanding(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Warn("Could not load pending automations. Retrying.")
			if retryAt.IsZero() {
				retryAt = time.Now().Add(dispatchRetry)
			}
		}
		for _, fid := range ids {
			if _, loaded := watching.LoadOrStore(fid, true); loaded {
				continue
			}
			wg.Go(func() {
				defer watching.Delete(fid)
				again := false
				if err := s.execute(ctx, fid); err != nil {
					if ctx.Err() == nil {
						slog.Warn("Could not reconcile automation firing. Retrying.")
						again = true
					}
				} else if ctx.Err() == nil {
					// Re-check if the firing is still open (for example while a
					// Machine is provisioning, or to rejoin a committed claim after
					// Start returned an error and finish updated no pending row).
					again = s.isOutstanding(ctx, fid)
				}
				if !again {
					return
				}
				// Keep fid in watching across the cooldown so concurrent wakes
				// cannot relaunch it early or spin on repeated errors.
				timer := time.NewTimer(dispatchRetry)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
				watching.Delete(fid)
				select {
				case recheck <- struct{}{}:
				default:
				}
			})
		}
		var timer *time.Timer
		var timerC <-chan time.Time
		if !retryAt.IsZero() {
			timer = time.NewTimer(max(time.Until(retryAt), 0))
			timerC = timer.C
		}
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-s.changed:
		case <-recheck:
		case <-timerC:
			retryAt = time.Time{}
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (s *Service) isOutstanding(ctx context.Context, key id.Firing) bool {
	var open bool
	err := s.db.Read(ctx, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM firings WHERE id=? AND status IN ('pending','dispatching','running'))`, key).Scan(&open)
	})
	return err != nil || open
}

func (s *Service) outstanding(ctx context.Context) (ids []id.Firing, err error) {
	err = s.db.Read(ctx, func(tx *store.Tx) error {
		rows, err := tx.Query(`SELECT id FROM firings WHERE status IN ('pending','dispatching','running') ORDER BY position`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key id.Firing
			if err := rows.Scan(&key); err != nil {
				return err
			}
			ids = append(ids, key)
		}
		return rows.Err()
	})
	return ids, err
}

var errWithdrawn = errors.New("automation firing no longer pending")

// The command receipt and this claim commit together, after acquisition.
// A stale assignment must not let an old request launch with new rights.
func (s *Service) claim(tx *store.Tx, f Firing, owner team.Subject) error {
	d, err := s.source(tx, candidate{owner.Project, f.AutomationID})
	if err != nil {
		return err
	}
	if d.Archived || !d.Enabled || d.owner.Agent != owner.Agent || d.owner.Machine != owner.Machine || d.owner.Cwd != owner.Cwd {
		return errWithdrawn
	}
	ready, err := s.ready(tx, owner.Machine)
	if err != nil {
		return err
	}
	if !ready {
		return errWithdrawn
	}
	res, err := tx.Exec(`UPDATE firings SET status='dispatching',machine=?,action=NULL,started=? WHERE id=? AND status='pending'`, owner.Machine, s.now().UnixMilli(), f.ID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return errWithdrawn
	}
	return err
}

func request(f Firing, owner team.Subject, action Action) (commands.Spec, error) {
	data, err := f.input()
	if err != nil {
		return commands.Spec{}, err
	}
	q := commands.Spec{Key: string(f.ID), Kind: commands.Automation, Machine: owner.Machine, Agent: owner.Agent, Cwd: owner.Cwd, Script: action.Bash, Stdin: append(data, '\n'), Timeout: time.Duration(action.TimeoutMS) * time.Millisecond}
	if action.Path != "" {
		// Never evaluate a path as shell source, including for ~/ expansion.
		q.Env = map[string]string{"AUTOMATION_SCRIPT": action.Path}
		q.Script = `exec /bin/bash -- "$AUTOMATION_SCRIPT"`
		if rest, home := strings.CutPrefix(action.Path, "~/"); home {
			q.Env["AUTOMATION_SCRIPT"] = rest
			q.Script = `exec /bin/bash -- "$HOME/$AUTOMATION_SCRIPT"`
		}
	}
	return q, nil
}

func (s *Service) execute(ctx context.Context, key id.Firing) error {
	var f Firing
	var owner team.Subject
	var raw []byte
	var ready bool
	err := s.db.Read(ctx, func(tx *store.Tx) error {
		var project id.Project
		var member id.Member
		err := tx.QueryRow(`SELECT d.project,d.member,f.action FROM firings f JOIN automations d ON d.id=f.automation WHERE f.id=?`, key).Scan(&project, &member, &raw)
		if err != nil {
			return missing(err)
		}
		owner, err = team.Primary(tx, project, member)
		if err != nil {
			return err
		}
		f, err = receipt(tx.QueryRow("SELECT "+columns+",data FROM firings WHERE id=?", key), member)
		if err != nil {
			return err
		}
		if f.Status == "pending" {
			ready, err = s.ready(tx, owner.Machine)
		}
		return err
	})
	if errors.Is(err, ErrMissing) {
		return nil
	}
	if errors.Is(err, problem.Unavailable) {
		return s.finish(ctx, f, "machine_unavailable", nil)
	}
	if err != nil {
		return err
	}
	switch f.Status {
	case "pending":
		if !ready {
			return nil
		}
		var action Action
		if err = json.Unmarshal(raw, &action); err != nil {
			return err
		}
		q, err := request(f, owner, action)
		if err != nil {
			return err
		}
		_, err = s.jobs.Start(ctx, q, func(tx *store.Tx) error { return s.claim(tx, f, owner) })
		if ctx.Err() != nil || errors.Is(err, errWithdrawn) || errors.Is(err, ErrMissing) {
			return nil
		}
		if err != nil {
			// A failed return after claim can't settle a command. finish only
			// matches 'pending' here; the next sweep will rejoin a committed one.
			return s.finish(ctx, f, "dispatch_failed", nil)
		}
		fault.Point("automations/script/started")
		f.Status = "dispatching"
		f.machine = owner.Machine
	case "dispatching", "running":
	// A lost receipt, even before execution, never authorizes a restart.
	default:
		return nil
	}
	var st commands.Status
	err = s.db.Read(ctx, func(tx *store.Tx) error { var err error; st, err = s.jobs.Lookup(tx, string(key)); return err })
	for ctx.Err() == nil {
		if errors.Is(err, problem.NotFound) {
			return s.finish(ctx, f, "dispatch_interrupted", nil)
		}
		if err != nil {
			return err
		}
		if !f.matches(owner.Agent, st) {
			return s.finish(ctx, f, "command_mismatch", nil)
		}
		if st.Done() {
			var exit *int
			reason := string(st.Command.State)
			if r := st.Command.Result; r != nil {
				exit = r.ExitCode
				if r.StoppedBy != "" {
					reason = string(r.StoppedBy)
				}
			}
			if st.Command.State == "exited" {
				reason = "nonzero_exit"
				if exit != nil && *exit == 0 {
					reason = ""
				}
			} else if st.Problem != "" {
				reason = st.Problem
			}
			return s.finish(ctx, f, reason, exit)
		}

		if f.Status != "running" && st.Command.State != commands.Dispatching {
			err = s.db.Write(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE firings SET status='running' WHERE id=? AND status='dispatching'`, key)
				return err
			})
			if err != nil {
				return err
			}
			f.Status = "running"
		}
		st, err = s.jobs.Wait(ctx, st.ID, time.Hour)
	}
	return nil
}

func (s *Service) finish(ctx context.Context, f Firing, reason string, exit *int) error {
	status := "failed"
	if reason == "" {
		status = "succeeded"
	}
	return s.db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE firings SET status=?,action=NULL,reason=?,exit_code=?,finished=? WHERE id=? AND status=?`, status, reason, exit, s.now().UnixMilli(), f.ID, f.Status)
		return err
	})
}
