package loop

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"sync"
	"syscall"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// Run starts turns and repairs until ctx ends, and returns when everything it
// started has settled. Agents have no goroutine while they are idle.
func (s *Service) Run(ctx context.Context, t Tools) error {
	s.mu.Lock()
	s.tools = t // Abandon can come from outside at any time.
	s.mu.Unlock()
	var work sync.WaitGroup
	defer work.Wait()
	work.Go(func() { s.writeArchives(ctx) })
	done := make(chan id.Agent)
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		found, err := s.scan(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			slog.Error("cannot read the inputs of agents, trying again", "error", err)
			found.next = time.Now().Add(time.Second)
		}
		for _, run := range found.repairs {
			s.start(ctx, &work, done, run.agent, Recovering, func(slot *slot) error { return s.recover(ctx, run.run, slot) })
		}
		for _, a := range found.limits {
			s.start(ctx, &work, done, a, Checking, func(slot *slot) error { return s.check(ctx, a, slot) })
		}
		for _, a := range found.ready {
			s.start(ctx, &work, done, a, Starting, func(slot *slot) error { return s.execute(ctx, a, slot) })
		}
		timer.Stop()
		if !found.next.IsZero() {
			timer.Reset(min(max(0, time.Until(found.next)), s.look))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-s.changed:
		case <-timer.C:
		case a := <-done:
			// Not earlier, so that a scan cannot start the agent twice. What arrived
			// while the slot was given back is found by the next scan.
			s.mu.Lock()
			slot := s.slots[a]
			project, member := slot.project, slot.member
			delete(s.slots, a)
			s.mu.Unlock()
			s.hint(project, member)
		}
	}
}

// start reserves an agent and does the work, or wakes whoever has it already.
func (s *Service) start(ctx context.Context, all *sync.WaitGroup, done chan<- id.Agent, a id.Agent, phase Phase, work func(*slot) error) {
	s.mu.Lock()
	have := s.slots[a]
	own := &slot{wake: make(chan struct{}, 1), phase: phase, since: time.Now()}
	if have == nil {
		s.slots[a] = own
	}
	s.mu.Unlock()
	if have != nil {
		pulse(have.wake)
		return
	}
	all.Go(func() {
		err := work(own)
		if missing := errors.Is(err, problem.NotFound); err != nil && !missing && ctx.Err() == nil {
			slog.Error("an agent cannot continue, trying again", "agent", a, "error", err)
			select {
			case <-time.After(time.Second):
			case <-ctx.Done():
			}
		}
		select {
		case done <- a:
		case <-ctx.Done():
		}
	})
}

func (s *Service) occupy(slot *slot, run id.Run, stop context.CancelFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	slot.run, slot.stop = run, stop
}

type found struct {
	ready   []id.Agent // Can start a turn, or steer into one.
	limits  []id.Agent // Wait for a limit that may be over.
	repairs []uncertainRun
	next    time.Time // When something is due that is not yet. Zero if nothing is.
}

type uncertainRun struct {
	agent id.Agent
	run   id.Run
}

// scan finds all work from the tables alone. Signals only make it look sooner.
func (s *Service) scan(ctx context.Context) (f found, err error) {
	now := time.Now().UnixMilli()
	soon := func(due int64) {
		if at := time.UnixMilli(due); f.next.IsZero() || at.Before(f.next) {
			f.next = at
		}
	}
	err = s.db.Read(ctx, func(tx *store.Tx) error {
		f = found{}
		var waiting []id.Agent
		limited := map[id.Agent]bool{}
		rows, err := tx.Query(`SELECT i.agent, coalesce(w.due, 0), coalesce(w.reason='limit' AND w.due>0, 0) FROM (SELECT DISTINCT agent FROM inputs WHERE run IS NULL) i
 LEFT JOIN loops l ON l.agent=i.agent LEFT JOIN waits w ON w.agent=i.agent
 WHERE coalesce(l.paused, 0)=0 AND coalesce(l.problem, '')='' AND coalesce(w.due, 0)>=0
 AND NOT EXISTS(SELECT 1 FROM turns t WHERE t.agent=i.agent AND t.state IN ('active', 'uncertain') AND t.state='uncertain')`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a id.Agent
			var due int64
			var limit bool
			if err := rows.Scan(&a, &due, &limit); err != nil {
				return err
			}
			if due > now {
				soon(due)
			} else {
				waiting, limited[a] = append(waiting, a), limit
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if waiting, err = team.Active(tx, waiting); err != nil {
			return err
		}
		for _, a := range waiting {
			if limited[a] {
				f.limits = append(f.limits, a)
			} else {
				f.ready = append(f.ready, a)
			}
		}
		// Also of paused and archived agents. With a problem, such as a refused account,
		// Core only looks until it knows whether it can settle the turn.
		rows, err = tx.Query(`SELECT t.agent, t.run, coalesce(r.due, 0) FROM turns t LEFT JOIN repairs r ON r.run=t.run
 LEFT JOIN loops l ON l.agent=t.agent WHERE t.state IN ('active', 'uncertain') AND t.state='uncertain' AND (coalesce(l.problem, '')='' OR coalesce(r.attempts, 0)<?)`, triesBeforeStuck)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var u uncertainRun
			var due int64
			if err := rows.Scan(&u.agent, &u.run, &due); err != nil {
				return err
			}
			if due > now {
				soon(due)
			} else {
				f.repairs = append(f.repairs, u)
			}
		}
		return rows.Err()
	})
	return f, err
}

// execute runs one turn of an agent. Only failures before the turn is stored are
// repeated here. Afterwards the provider may have seen the prompt.
func (s *Service) execute(ctx context.Context, agent id.Agent, slot *slot) error {
	for attempt := 0; ; attempt++ {
		a, err := s.admit(ctx, agent)
		if errors.Is(err, errChanged) || errors.Is(err, ErrUnsettled) {
			return nil
		}
		if err != nil {
			return err
		}
		if a.Role != team.Subagent { // Screens show no phase of it.
			s.show(slot, a.Project, a.Member)
		}
		stored := false
		owner := accounts.Owner{Project: a.Project, Member: a.Member, Agent: a.Agent}
		err = s.accounts.WithSelection(ctx, owner, a.choice, a.grants, func(ctx context.Context, p accounts.Sessions) error {
			plan, err := s.prepare(ctx, a, p)
			if plan.batch.empty() {
				return err
			}
			if err == nil {
				stored = true
				err = s.drive(ctx, a, plan, slot)
			}
			// Handoff preparation validates the same input as Run. A stored
			// attempt must settle before its inputs can be retried.
			if errors.Is(err, provider.ErrInvalidInput) && !errors.Is(err, ErrUnsettled) && !errors.Is(err, provider.ErrSessionLost) && !plan.batch.refusal {
				return s.refusedInput(ctx, a, plan, stored)
			}
			return err
		})
		switch {
		case err == nil || errors.Is(err, errChanged) || ctx.Err() != nil:
			return nil
		case stored || !transient(err) || attempt >= 2 && !errors.Is(err, accounts.ErrBusy):
			return s.failed(ctx, a, err)
		}
		select {
		case <-time.After(min(250*time.Millisecond<<min(attempt, 10), busyDelay)):
		case <-ctx.Done():
			return nil
		}
	}
}

// failed decides what a failure means for the agent: a delay, or a problem that
// somebody has to solve. It says nothing about an agent that has changed since.
func (s *Service) failed(ctx context.Context, a admission, failure error) error {
	_, limited := errors.AsType[*provider.LimitError](failure)
	return s.save(ctx, func(tx *store.Tx) error {
		open, err := unsettled(tx, a.Agent)
		if err != nil {
			return err
		}
		lasting, again := permanent(failure), transient(failure)
		if errors.Is(failure, provider.ErrLoginRefused) && !lasting {
			w, err := readWait(tx, a.Agent)
			if err != nil {
				return err
			}
			lasting = w.login && w.attempts >= loginTries
			again = !lasting
		}
		if open {
			switch {
			case lasting:
				if same, err := keepsAccount(tx, a.Agent, a.choice); err != nil || !same {
					return err // The next turn uses another account. This one is only settled.
				}
				return s.halt(tx, a.Subject, problemOf(failure), refusalOf(failure))
			case limited:
				return nil // Stored with the turn, see settle.
			case again || errors.Is(failure, provider.ErrSessionLost):
				return s.hold(tx, a.Subject, a.choice, failure) // After the repair.
			}
			return nil
		}
		if _, revision, err := team.AgentChoice(tx, a.Agent); err != nil || revision != a.revision {
			return err
		}
		if paused, err := isPaused(tx, a.Agent); err != nil || paused {
			return err
		}
		if limited || again {
			return s.hold(tx, a.Subject, a.choice, failure)
		}
		slog.Warn("an agent has stopped", "agent", a.Agent, "problem", problemOf(failure))
		return s.halt(tx, a.Subject, problemOf(failure), refusalOf(failure))
	})
}

// keepsAccount says whether the next turn of an agent uses the account of this choice.
// A failure of one account says nothing about another.
func keepsAccount(tx *store.Tx, a id.Agent, used accounts.Choice) (bool, error) {
	now, _, err := team.AgentChoice(tx, a)
	return now.Account == used.Account, err
}

// permanent failures stay the same until somebody signs in, changes the choice or
// grants more.
func permanent(err error) bool {
	for _, target := range []error{
		provider.ErrNotSignedIn, provider.ErrLogin, provider.ErrModel, provider.ErrUnsupported, provider.ErrIsolation, provider.ErrInvalidRequest,
		accounts.ErrDenied, accounts.ErrInvalid, accounts.ErrEffortRequired,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

func transient(err error) bool {
	if permanent(err) {
		return false
	}
	for _, target := range []error{
		provider.ErrSessionBusy, provider.ErrLimitsUnavailable, provider.ErrCapacityExceeded, provider.ErrWorkerLost, provider.ErrProfileBusy,
		provider.ErrLoginServer, accounts.ErrBusy, problem.Busy, problem.Offline, problem.Unavailable, context.DeadlineExceeded,
		syscall.ECONNRESET, syscall.ECONNREFUSED, syscall.ENETUNREACH, syscall.EHOSTUNREACH, syscall.EPIPE,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	n, ok := errors.AsType[net.Error](err)
	return ok && n.Timeout()
}
