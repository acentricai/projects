package loop

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

const (
	// So many times Core tries to look at an uncertain turn before somebody may give it
	// up, which takes at least half a minute. Without another problem it goes on
	// afterwards. A look which shows that Core cannot settle the turn counts as all.
	triesBeforeStuck = 5

	abandonTime = 30 * time.Second
)

var (
	errStillOpen = problem.Busy.Errorf("Core is still finding out how the turn ended, try again later")
	errMayRun    = problem.Busy.Errorf("something of the turn may still run, try again later")
)

// Abandon continues an agent without a turn that Core cannot settle, see Status.Stuck.
// For Core the turn is rolled back. The provider is not told, so its session may still
// contain the turn, and no turn ever uses that session again.
//
// The turn may have finished after all, and then its answer is lost. So this is never
// Core's own decision. Allowed says whether the caller may decide it for this agent.
// Nothing happens if the turn is settled by now.
func (s *Service) Abandon(ctx context.Context, run id.Run, allowed func(*store.Tx, team.Subject) error) error {
	ctx, cancel := context.WithTimeout(ctx, abandonTime)
	defer cancel()
	var t turn
	var open bool
	look := func(tx *store.Tx) (err error) {
		if t, err = readTurn(tx, run); errors.Is(err, sql.ErrNoRows) {
			return problem.NotFound.Errorf("there is no such turn")
		}
		if err != nil {
			return err
		}
		if err := allowed(tx, t.Subject); err != nil {
			return err
		}
		open, err = abandonable(tx, run)
		return err
	}
	if err := s.db.Read(ctx, look); err != nil || !open {
		return err
	}
	// With the slot taken, nobody looks at the turn or starts the next one.
	if !s.take(t) {
		return errStillOpen
	}
	defer s.leave(t)
	// A write, so that the agent is not deleted meanwhile, see recover.
	if err := s.db.Write(ctx, look); err != nil || !open {
		return err
	}
	found, err := s.evidence(ctx, t, nil)
	if err != nil {
		return err
	}
	ended := false
	err = s.accounts.WithEnded(ctx, t.choice.Account, t.session, func(ctx context.Context) error {
		ended = true
		fault.Point("loop/abandon/before-save")
		err := s.db.Write(ctx, func(tx *store.Tx) error {
			// A resume may have asked for new tries meanwhile. That changes nothing: the
			// turn is over, and the caller has decided.
			if err := look(tx); err != nil && !errors.Is(err, errStillOpen) || !open {
				return err
			}
			if err := s.rollback(tx, t, found); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE turns SET abandoned=1 WHERE run=?`, run); err != nil {
				return err
			}
			// Any other problem is still there without this turn, such as a refused account.
			_, err := tx.Exec(`UPDATE loops SET problem='' WHERE agent=? AND problem=?`, t.Agent, ReconciliationRequired)
			return err
		})
		if err == nil {
			fault.Point("loop/abandon/after-save")
		}
		return err
	})
	if err != nil && !ended && ctx.Err() == nil {
		return errMayRun
	}
	return err
}

// abandonable says whether a turn is still open. If it is but not stuck, that is also
// the error errStillOpen.
func abandonable(tx *store.Tx, run id.Run) (open bool, err error) {
	var state string
	var tries int
	err = tx.QueryRow(`SELECT t.state, coalesce(r.attempts, 0) FROM turns t LEFT JOIN repairs r ON r.run=t.run WHERE t.run=?`, run).Scan(&state, &tries)
	switch {
	case err != nil:
		return false, err
	case state != "active" && state != "uncertain":
		return false, nil
	case !hopeless(state, tries):
		return true, errStillOpen
	}
	return true, nil
}

// hopeless says whether Core has tried to settle a turn and could not.
func hopeless(state string, tries int) bool {
	return state == "uncertain" && tries >= triesBeforeStuck
}

// StuckTurn is a turn that Core cannot settle, and whose it is.
type StuckTurn struct {
	team.Subject
	Run id.Run
}

// StuckTurns returns the turns of all projects that somebody can abandon now.
func (s *Service) StuckTurns(tx *store.Tx) (out []StuckTurn, err error) {
	left, err := runs(tx.Query(`SELECT run FROM turns WHERE state IN ('active', 'uncertain') AND state='uncertain' ORDER BY +number`))
	if err != nil {
		return nil, err
	}
	if len(left) == 0 {
		return nil, nil
	}
	turns := make([]turn, 0, len(left))
	agents := make([]id.Agent, 0, len(left))
	for _, run := range left {
		t, err := readTurn(tx, run)
		if err != nil {
			return nil, err
		}
		turns = append(turns, t)
		agents = append(agents, t.Agent)
	}
	all, err := s.Status(tx, agents)
	if err != nil {
		return nil, err
	}
	for _, t := range turns {
		if all[t.Agent].Stuck {
			out = append(out, StuckTurn{t.Subject, t.run})
		}
	}
	return out, nil
}

// take reserves an agent that nobody works for.
func (s *Service) take(t turn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tools == nil || s.slots[t.Agent] != nil {
		return false
	}
	s.slots[t.Agent] = &slot{wake: make(chan struct{}, 1), phase: Recovering, since: time.Now()}
	return true
}

func (s *Service) leave(t turn) {
	s.mu.Lock()
	delete(s.slots, t.Agent)
	s.mu.Unlock()
	s.hint(t.Project, t.Member)
	s.signal()
}
