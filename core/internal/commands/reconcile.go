package commands

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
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
	const (
		retention    = 7 * 24 * time.Hour
		reclaimPages = 1024 // Up to 4 MiB per hour, in 64-page slices.
	)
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
			if err := s.db.Reclaim(ctx, reclaimPages); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				slog.Warn("could not reclaim freed database pages", "error", err)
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
// Only definitive pre-write disconnects may retry. Any ambiguous reply
// falls through to lookup by the saved Host ID.
func (s *Service) dispatch(job launch) {
	c, native := job.status.ID, job.opts.ID
	// Register before the read so a restart can never miss an in-flight
	// launch, even when the dispatcher is stalled before the first byte.
	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
	s.mu.Lock()
	s.sending[c] = cancel
	s.mu.Unlock()
	defer func() { cancel(); s.mu.Lock(); delete(s.sending, c); s.mu.Unlock() }()
	var cmd link.Command
	var st Status
	var err error
	for {
		st, err = s.read(s.ctx, c)
		if err != nil || st.Done() {
			return
		}
		if st.StopRequested {
			s.publish(c, link.Command{ID: native, State: link.Stopped, Result: &link.CommandResult{StoppedBy: link.StopRequested}}, "")
			return
		}
		fault.Point("commands/dispatch/before-send")
		if ctx.Err() != nil {
			s.publish(c, link.Command{ID: native, State: Failed}, "not_sent")
			return
		}
		if job.lease.Ready() {
			if job.script != "" {
				cmd, err = job.lease.Machine.Bash(ctx, job.script, job.opts)
			} else {
				cmd, err = job.lease.Machine.Exec(ctx, job.program, job.args, job.opts)
			}
			if !errors.Is(err, link.ErrNotSent) {
				break
			}
		}
		// Keep the original deadline, command ID and hold. Check stop and
		// restart again after waiting; neither should launch delayed work.
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
		if ctx.Err() != nil || job.lease.Reconnect(ctx) != nil {
			s.publish(c, link.Command{ID: native, State: Failed}, "not_sent")
			return
		}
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
	for s.ctx.Err() == nil {
		err := s.db.Write(s.ctx, func(tx *store.Tx) error {
			st, err := get(tx, c)
			if err != nil || st.Done() {
				return err
			}
			st.Command, st.Problem = cmd, problem
			return s.saveObservation(tx, st)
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

func requestStop(ctx context.Context, m link.Machine, native link.CommandID) error {
	stop, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return m.StopCommand(stop, native)
}

// monitor never submits a script. A new supervisor may briefly have its
// launch lock but no published record. Require repeated online misses
// before declaring an unacknowledged execution lost.
func (s *Service) monitor(c id.Command) {
	// Register before reading the durable stop bit so Stop either wakes
	// the old wait or finds us already observing its committed intent.
	waiting, wake := context.WithCancel(s.ctx)
	s.mu.Lock()
	s.watching[c] = wake
	s.mu.Unlock()
	defer func() {
		wake()
		s.mu.Lock()
		delete(s.watching, c)
		s.mu.Unlock()
	}()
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
			wait := 10 * time.Second
			if st.StopRequested {
				waiting = s.ctx // Only the wait before a stop is interruptible by Stop.
				// A reconnect between StopCommand and WaitCommand can turn a
				// failed stop into a full long poll of a still-running process.
				if requestStop(s.ctx, m, cmdID) != nil {
					wait = time.Second
				}
			}
			ctx, cancel := context.WithTimeout(waiting, 15*time.Second)
			if st.Command.State == Dispatching {
				wait = 0
			}
			fault.Point("commands/observe/before-wait")
			cmd, err := m.WaitCommand(ctx, cmdID, wait)
			fault.Point("commands/observe/after-wait")
			cancel()
			if err != nil && waiting.Err() != nil {
				continue
			}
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

func (s *Service) saveObservation(tx *store.Tx, st Status) error {
	c := st.ID
	data, err := json.Marshal(st.Command)
	if err != nil {
		return err
	}
	var finished int64
	if st.Done() {
		st.FinishedAt = time.Now().UTC().Truncate(time.Millisecond)
		finished = st.FinishedAt.UnixMilli()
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
	_, err = tx.Exec(`UPDATE commands SET snapshot=?,problem=?,finished=? WHERE id=?`, string(data), st.Problem, finished, c)
	return err
}

// InterruptMachine retires all unfinished claims in the transaction that
// requests a restart or removal. A late reply cannot
// replace a terminal snapshot.
func (s *Service) InterruptMachine(tx *store.Tx, m id.Machine, next machines.State) error {
	select {
	case <-s.ready:
	default:
		return problem.Unavailable
	}
	rows, err := tx.Query(columns+`WHERE machine=? AND finished=0`, m)
	if err != nil {
		return err
	}
	defer rows.Close()
	var jobs []Status
	for rows.Next() {
		st, err := scan(rows)
		if err != nil {
			return err
		}
		jobs = append(jobs, st)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, st := range jobs {
		st.Command.State, st.Command.Result, st.Problem = link.Lost, &link.CommandResult{}, OutcomeUnknown
		if next == machines.Restarting && st.Kind == AgentBash {
			st.Problem = ownerRestart
		}
		if err := s.saveObservation(tx, st); err != nil {
			return err
		}
	}
	return nil
}
