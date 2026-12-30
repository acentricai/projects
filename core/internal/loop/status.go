package loop

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// Problem is why an agent has stopped until somebody acts. The provider's own text
// is never shown, because it can contain anything.
type Problem string

const (
	ReconciliationRequired Problem = "reconciliation_required" // It is not known how the last turn ended.
	SelectionDenied        Problem = "selection_denied"
	AuthenticationRequired Problem = "authentication_required"
	ModelUnavailable       Problem = "model_unavailable"
	ProviderUnavailable    Problem = "provider_unavailable"
	HandoffUnsupported     Problem = "handoff_unsupported"
	LimitReached           Problem = "limit_reached"
	ImagesUnavailable      Problem = "images_unavailable" // The stored images are not the ones that arrived.
)

func problemOf(err error) Problem {
	switch {
	case errors.Is(err, accounts.ErrDenied), errors.Is(err, accounts.ErrInvalid), errors.Is(err, accounts.ErrEffortRequired):
		return SelectionDenied
	case errors.Is(err, provider.ErrNotSignedIn), errors.Is(err, provider.ErrLogin):
		return AuthenticationRequired
	case errors.Is(err, provider.ErrModel), errors.Is(err, provider.ErrUnsupported):
		return ModelUnavailable
	case errors.Is(err, errImages):
		return ImagesUnavailable
	case errors.Is(err, errHandoff):
		return HandoffUnsupported
	case errors.Is(err, ErrUnsettled), errors.Is(err, provider.ErrSessionLost):
		return ReconciliationRequired
	}
	return ProviderUnavailable
}

// halt stops an agent with a problem. A resume, a direct input or a commit ends it.
func (s *Service) halt(tx *store.Tx, who team.Subject, p Problem) error {
	if _, err := tx.Exec(`INSERT INTO loops(agent, problem) VALUES(?, ?) ON CONFLICT(agent) DO UPDATE SET problem=excluded.problem`, who.Agent, p); err != nil {
		return err
	}
	return s.touch(tx, who.Member)
}

// Reason is why an agent waits before its next turn.
type Reason string

const (
	Failure  Reason = "failure"  // Something failed that may work soon.
	Limit    Reason = "limit"    // The account has reached a limit.
	Recovery Reason = "recovery" // The last turn is being looked at.
)

// hold keeps an agent from starting turns: after a failure for a while that gets
// longer, at a limit until somebody continues it. It does nothing if the next turn
// uses another choice, because the failure says nothing about that one.
func (s *Service) hold(tx *store.Tx, a id.Agent, saved accounts.Choice, reason Reason) error {
	now, _, _, err := team.Assignment(tx, a)
	if err != nil || now != saved {
		return err
	}
	var attempts int
	if err := tx.QueryRow(`SELECT coalesce(max(attempts), 0) FROM waits WHERE agent=? AND reason=?`, a, reason).Scan(&attempts); err != nil {
		return err
	}
	due := int64(-1)
	if reason == Failure {
		due = time.Now().Add(backoff(attempts)).UnixNano()
	}
	_, err = tx.Exec(`INSERT OR REPLACE INTO waits(agent, reason, due, attempts) VALUES(?, ?, ?, ?)`, a, reason, due, attempts+1)
	tx.AfterCommit(s.signal)
	return err
}

func isPaused(tx *store.Tx, a id.Agent) (paused bool, err error) {
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM loops WHERE agent=? AND paused)`, a).Scan(&paused)
	return paused, err
}

// Pause stops an agent, and its running turn. Commands that it has started continue.
func (s *Service) Pause(tx *store.Tx, a id.Agent) error {
	who, err := team.Find(tx, a)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO loops(agent, paused) VALUES(?, 1) ON CONFLICT(agent) DO UPDATE SET paused=1`, a); err != nil {
		return err
	}
	runs, err := running(tx, []id.Agent{a})
	if err != nil {
		return err
	}
	return errors.Join(s.Interrupt(tx, runs), s.touch(tx, who.Member))
}

// Resume continues an agent at once, whatever stopped it. An uncertain turn is
// looked at again, which does not mean that it is safe to repeat.
func (s *Service) Resume(tx *store.Tx, a id.Agent) error {
	who, err := team.Find(tx, a)
	if err != nil {
		return err
	}
	return errors.Join(release(tx, a, true), s.touch(tx, who.Member))
}

// release ends a pause and a problem. Only force ends a delay that is still running.
func release(tx *store.Tx, a id.Agent, force bool) error {
	if _, err := tx.Exec(`UPDATE loops SET paused=0, problem='' WHERE agent=?`, a); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM waits WHERE agent=? AND (due<0 OR ?)`, a, force); err != nil || !force {
		return err
	}
	_, err := tx.Exec(`UPDATE repairs SET due=0 WHERE run IN (SELECT run FROM turns WHERE agent=? AND state IN ('active', 'uncertain') AND state='uncertain')`, a)
	return err
}

func running(tx *store.Tx, agents []id.Agent) ([]id.Run, error) {
	list, err := json.Marshal(agents)
	if err != nil {
		return nil, err
	}
	return runs(tx.Query(`SELECT run FROM turns WHERE state IN ('active', 'uncertain') AND state='active'
 AND agent IN (SELECT value FROM json_each(?))`, string(list)))
}

func runs(rows *sql.Rows, err error) (all []id.Run, _ error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var run id.Run
		if err := rows.Scan(&run); err != nil {
			return nil, err
		}
		all = append(all, run)
	}
	return all, rows.Err()
}

// GrantsChanged cancels the running turns of these agents that the new grants no
// longer allow, and gives agents that were stopped by the old ones another chance.
// Call it in the transaction that changes the grants.
func (s *Service) GrantsChanged(tx *store.Tx, agents []id.Agent, before, after accounts.Grants) error {
	runs, err := running(tx, agents)
	if err != nil {
		return err
	}
	runs = slices.DeleteFunc(runs, func(run id.Run) bool {
		t, e := readTurn(tx, run)
		err = errors.Join(err, e)
		return e != nil || stillAllowed(t.choice, before, after)
	})
	if err != nil {
		return err
	}
	list, err := json.Marshal(agents)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE loops SET problem='' WHERE problem IN (?, ?) AND agent IN (SELECT value FROM json_each(?))`, SelectionDenied, ModelUnavailable, string(list)); err != nil {
		return err
	}
	tx.AfterCommit(s.signal)
	return s.Interrupt(tx, runs)
}

// stillAllowed is also false if the effort is not named and a level is newly
// disabled, because only the provider knows whether that is the one in use.
func stillAllowed(c accounts.Choice, before, after accounts.Grants) bool {
	old, now := before[c.Account][c.Model], after[c.Account][c.Model]
	if old == nil || now == nil || now.DisablePersistent && c.Persistent {
		return false
	}
	return !slices.ContainsFunc(now.DisabledReasoning, func(level provider.Reasoning) bool {
		return level == c.Reasoning || c.Reasoning == "" && !c.Persistent && !slices.Contains(old.DisabledReasoning, level)
	})
}

// InUse says whether a turn that is running or uncertain needs this account. It
// must not be removed then.
func InUse(tx *store.Tx, account id.Account) (used bool, err error) {
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM turns WHERE account=? AND state IN ('active', 'uncertain'))`, account).Scan(&used)
	return used, err
}

// Activity is what an agent does. An archived agent is archived even if it is also
// paused, and a paused one is paused even while its last turn ends.
type Activity string

const (
	Archived Activity = "archived"
	Paused   Activity = "paused"
	Working  Activity = "working"
	Idle     Activity = "idle"
)

// Phase is what a turn is doing.
type Phase string

const (
	Starting     Phase = "starting"
	Inference    Phase = "inference"
	ToolsRunning Phase = "tools"
	Compacting   Phase = "compacting"
	Settling     Phase = "settling"
	Recovering   Phase = "recovering"
)

func (s *Service) setPhase(slot *slot, p Phase) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if slot.phase != p {
		slot.phase, slot.since = p, time.Now()
	}
}

// Status is the state of an agent. It does not cover its commands and subagents,
// which can be busy while the agent is idle.
type Status struct {
	Activity Activity
	Paused   bool            // Also while the agent is archived.
	Phase    Phase           // Only while a turn is prepared, runs or settles.
	Since    time.Time       // Of the phase.
	Run      id.Run          // The turn that is running or uncertain.
	Choice   accounts.Choice // Of that turn.
	Problem  Problem
	Waiting  Reason
	Until    time.Time // Zero if it waits for a person.
	Inputs   int       // Waiting for a turn.
}

// Status returns the state of each agent that exists.
func (s *Service) Status(tx *store.Tx, ids []id.Agent) (map[id.Agent]Status, error) {
	out := make(map[id.Agent]Status, len(ids))
	active, err := team.Active(tx, ids)
	if err != nil {
		return nil, err
	}
	for _, a := range ids {
		if _, err := team.Find(tx, a); errors.Is(err, problem.NotFound) {
			continue
		} else if err != nil {
			return nil, err
		}
		st := Status{Activity: Idle}
		var paused bool
		var state string
		var due, repair int64
		err := tx.QueryRow(`SELECT coalesce(l.paused, 0), coalesce(l.problem, ''), coalesce(w.reason, ''), coalesce(w.due, 0),
 coalesce(t.run, ''), coalesce(t.state, ''), coalesce(t.account, ''), coalesce(t.model, ''), coalesce(t.reasoning, ''), coalesce(t.persistent, 0), coalesce(r.due, 0),
 (SELECT count(*) FROM inputs i WHERE i.agent=a.value AND i.run IS NULL)
 FROM (SELECT ? AS value) a LEFT JOIN loops l ON l.agent=a.value LEFT JOIN waits w ON w.agent=a.value
 LEFT JOIN turns t ON t.agent=a.value AND t.state IN ('active', 'uncertain') LEFT JOIN repairs r ON r.run=t.run`, a).
			Scan(&paused, &st.Problem, &st.Waiting, &due, &st.Run, &state, &st.Choice.Account, &st.Choice.Model, &st.Choice.Reasoning, &st.Choice.Persistent, &repair, &st.Inputs)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		now := s.ended[a]
		if slot := s.slots[a]; slot != nil {
			now.phase, now.since = slot.phase, slot.since
		} else if now.run != st.Run {
			now = ended{}
		}
		s.mu.Unlock()
		if now.phase != "" && now.phase != Recovering {
			st.Activity, st.Phase, st.Since = Working, now.phase, now.since
		}
		switch {
		case state == "uncertain" && st.Phase == "" && st.Problem == "":
			st.Problem, st.Waiting, due = ReconciliationRequired, Recovery, repair
		case st.Problem != "":
			st.Waiting, due = "", 0
		case st.Waiting == Limit:
			st.Problem = LimitReached
		case st.Waiting == Failure && due <= time.Now().UnixNano():
			st.Waiting = "" // It may start again. The row only counts the attempts.
		}
		if due > 0 && st.Waiting != "" {
			st.Until = time.Unix(0, due).UTC()
		}
		if st.Paused = paused; paused {
			st.Activity = Paused
		}
		if !slices.Contains(active, a) {
			st.Activity = Archived
		}
		out[a] = st
	}
	return out, nil
}
