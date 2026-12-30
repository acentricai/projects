package commands

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
)

// Run owns dispatch and observation goroutines. The two paths meet only
// after dispatch; records on disk never enter the launch channel.
func (s *Service) Run(ctx context.Context, h Handlers) error {
	ctx, cancel := context.WithCancel(ctx)
	var tasks sync.WaitGroup
	defer close(s.stopped)
	defer tasks.Wait()
	defer cancel()
	s.ctx, s.handlers = ctx, h
	var unfinished []id.Command
	err := s.db.Write(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE commands SET delivery=? WHERE kind=? AND delivery=''`, Recovered, AgentBash); err != nil {
			return err
		}
		rows, err := tx.Query(`SELECT id FROM commands WHERE finished=0`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c id.Command
			if err := rows.Scan(&c); err != nil {
				return err
			}
			unfinished = append(unfinished, c)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	const retention = 7 * 24 * time.Hour
	if err := s.prune(ctx, time.Now().Add(-retention)); err != nil {
		return err
	}
	for _, c := range unfinished {
		tasks.Go(func() { s.monitor(c) })
	}
	if h.Deliver != nil {
		tasks.Go(s.deliveries)
	}
	close(s.ready)
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := s.prune(ctx, time.Now().Add(-retention)); err != nil {
				return err
			}
		case job := <-s.launches:
			tasks.Go(func() {
				s.dispatch(job)
				close(job.ack)
				c := job.status.ID
				job = launch{} // don't keep caller inputs alive while observing
				s.monitor(c)
			})
		}
	}
}

// Only this path executes anything, and only for a newly created record.
// Offline or ambiguous replies fall through to lookup by the saved Host ID.
func (s *Service) dispatch(job launch) {
	c, native := job.status.ID, job.opts.ID
	st, err := s.read(s.ctx, c)
	if err != nil {
		return
	}
	if st.Done() {
		return
	}
	if st.StopRequested {
		s.publish(c, link.Command{ID: native, State: link.Stopped, Result: &link.CommandResult{StoppedBy: link.StopRequested}}, "")
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
	defer cancel()
	var cmd link.Command
	fault.Point("commands/dispatch/before-send")
	if ctx.Err() != nil {
		return
	}
	if !job.machine.Info().Online {
		s.publish(c, link.Command{ID: native, State: Failed}, "not_sent")
		return
	}
	if job.script != "" {
		cmd, err = job.machine.Bash(ctx, job.script, job.opts)
	} else {
		cmd, err = job.machine.Exec(ctx, job.program, job.args, job.opts)
	}
	fault.Point("commands/dispatch/after-send")
	if err == nil && cmd.ID == native && cmd.Validate() == nil {
		s.publish(c, cmd, "")
		return
	}
	var problem string
	switch {
	case errors.Is(err, link.ErrNotFound):
		problem = "executable_or_directory_missing"
	case errors.Is(err, link.ErrDenied):
		problem = "denied"
	case errors.Is(err, link.ErrInvalid):
		problem = "invalid"
	case errors.Is(err, link.ErrConflict):
		problem = "conflict"
	default:
		// The request may have reached the supervisor. Keep the durable hold
		// and observe by ID instead of claiming success or sending again.
		s.publish(c, st.Command, OutcomeUnknown)
		return
	}
	s.publish(c, link.Command{ID: native, State: Failed}, problem)
}

// One observer per command. Merge any concurrent stop or delivery decision
// under the writer and only wake waiters after the result is durable.
func (s *Service) publish(c id.Command, cmd link.Command, problem string) {
	data, err := json.Marshal(cmd)
	if err != nil {
		return
	}
	for s.ctx.Err() == nil {
		err := s.db.Write(s.ctx, func(tx *store.Tx) error {
			st, err := get(tx, c)
			if err != nil || st.Done() {
				return err
			}
			st.Command, st.Problem = cmd, problem
			var finished int64
			if st.Done() {
				st.FinishedAt = time.Now().UTC()
				finished = st.FinishedAt.UnixNano()
				if err := s.machines.ReleaseCommand(tx, st.Machine); err != nil {
					return err
				}
				if err := s.activity(tx, st); err != nil {
					return err
				}
				tx.AfterCommit(func() { s.finished(c) })
				if st.pending() {
					tx.AfterCommit(s.signal)
				}
			}
			_, err = tx.Exec(`UPDATE commands SET snapshot=?,problem=?,finished=? WHERE id=?`, string(data), problem, finished, c)
			return err
		})
		if err == nil {
			return
		}
		s.pause(time.Second)
	}
}

func (s *Service) pause(delay time.Duration) {
	select {
	case <-s.ctx.Done():
	case <-time.After(delay):
	}
}

func requestStop(ctx context.Context, m link.Machine, native link.CommandID) {
	stop, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = m.StopCommand(stop, native)
}

// monitor never submits a script. A new supervisor may briefly have its
// launch lock but no published record. Require repeated online misses
// before declaring an unacknowledged execution lost.
func (s *Service) monitor(c id.Command) {
	var missing time.Time
	delay := 100 * time.Millisecond
	for s.ctx.Err() == nil {
		st, err := s.read(s.ctx, c)
		if errors.Is(err, problem.NotFound) {
			return
		}
		if err != nil {
			s.pause(time.Second)
			continue
		}
		if st.Done() {
			return
		}
		m, err := s.machines.CommandHost(s.ctx, st.Machine)
		if err != nil {
			missing = time.Time{}
		} else {
			cmdID := st.Command.ID
			if st.StopRequested {
				requestStop(s.ctx, m, cmdID)
			}
			ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
			wait := 10 * time.Second
			if st.Command.State == Dispatching {
				wait = 0
			}
			fault.Point("commands/observe/before-wait")
			cmd, err := m.WaitCommand(ctx, cmdID, wait)
			fault.Point("commands/observe/after-wait")
			cancel()
			if err == nil && cmd.ID == cmdID && cmd.Validate() == nil {
				missing = time.Time{}
				delay = 100 * time.Millisecond
				if cmd.State != st.Command.State || st.Problem != "" {
					s.publish(c, cmd, "")
					if cmd.State.Done() {
						return
					}
				}
				continue
			}
			if errors.Is(err, link.ErrNotFound) && m.Info().Online {
				if missing.IsZero() {
					missing = time.Now()
				}
				if st.Command.State != Dispatching || time.Since(missing) >= 3*time.Second {
					cmd = st.Command
					cmd.State, cmd.Result = link.Lost, &link.CommandResult{}
					s.publish(c, cmd, "host_record_missing")
					return
				}
			} else {
				missing = time.Time{}
			}
		}
		if st.Problem == "" {
			s.publish(c, st.Command, OutcomeUnknown)
		}
		s.pause(delay)
		delay = min(2*delay, 2*time.Second)
	}
}
