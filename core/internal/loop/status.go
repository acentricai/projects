package loop

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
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
	ArchiveUnavailable     Problem = "archive_unavailable" // The history cannot be saved for another session.
	LimitReached           Problem = "limit_reached"
	ImagesUnavailable      Problem = "images_unavailable" // The stored images are not the ones that arrived.
)

func problemOf(err error) Problem {
	switch {
	case errors.Is(err, accounts.ErrDenied), errors.Is(err, accounts.ErrInvalid), errors.Is(err, accounts.ErrEffortRequired):
		return SelectionDenied
	case errors.Is(err, provider.ErrNotSignedIn), errors.Is(err, provider.ErrLogin), errors.Is(err, provider.ErrLoginRefused):
		return AuthenticationRequired
	case errors.Is(err, provider.ErrModel), errors.Is(err, provider.ErrUnsupported):
		return ModelUnavailable
	case errors.Is(err, errImages):
		return ImagesUnavailable
	case errors.Is(err, errArchive):
		return ArchiveUnavailable
	case errors.Is(err, ErrUnsettled), errors.Is(err, provider.ErrSessionLost):
		return ReconciliationRequired
	}
	return ProviderUnavailable
}

// refusalOf is why the provider does not accept the account, or empty.
func refusalOf(err error) provider.Refusal {
	if e, ok := errors.AsType[*provider.RefusedError](err); ok {
		return e.Refusal
	}
	return ""
}

// halt stops an agent with a problem, and tells its parent, or the journal and the
// Manager. A resume, a direct input or a commit ends it.
func (s *Service) halt(tx *store.Tx, who team.Subject, p Problem, refusal provider.Refusal) error {
	var last Problem
	if err := tx.QueryRow(`SELECT coalesce(max(problem), '') FROM loops WHERE agent=?`, who.Agent).Scan(&last); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO loops(agent, problem, refusal) VALUES(?, ?, ?) ON CONFLICT(agent) DO UPDATE SET problem=excluded.problem, refusal=excluded.refusal`, who.Agent, p, refusal); err != nil {
		return err
	}
	if who.Role == team.Subagent {
		if err := s.tellParent(tx, who, p); err != nil {
			return err
		}
	} else if p != last {
		data, err := json.Marshal(map[string]Problem{"reason": p})
		if err != nil {
			return err
		}
		if err := s.log.Record(tx, events.Event{Project: who.Project, Member: who.Member, Type: events.MemberFailed, Data: data}); err != nil {
			return err
		}
		if last == "" {
			if err := s.tellStop(tx, who, p); err != nil {
				return err
			}
		}
	}
	return s.touch(tx, who.Project, who.Member)
}

// tellParent says that a subagent has stopped. An uncertain turn can lead to the
// same problem again and again, for example after each restart. That is one notice.
func (s *Service) tellParent(tx *store.Tx, who team.Subject, p Problem) error {
	parent, err := team.Find(tx, who.Parent)
	if err != nil {
		return err
	}
	run := id.New[id.Run]()
	err = tx.QueryRow(`SELECT run FROM turns WHERE agent=? AND state IN ('active', 'uncertain')`, who.Agent).Scan(&run)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return s.Enqueue(tx, parent.Agent, Input{
		Key: fmt.Sprintf("problem:%s:%s:%s", who.Agent, run, p), Kind: KindSystem, Delivery: team.Notice,
		Text: fmt.Sprintf("Subagent %s (%s) stopped with %s. Check its status before retrying.", who.Name, who.Agent, p),
	})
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
	return errors.Join(s.Interrupt(tx, runs), s.touch(tx, who.Project, who.Member))
}

// Resume continues an agent at once, whatever stopped it. An uncertain turn is
// looked at again, which does not mean that it is safe to repeat.
func (s *Service) Resume(tx *store.Tx, a id.Agent) error {
	who, err := team.Find(tx, a)
	if err != nil {
		return err
	}
	return errors.Join(release(tx, a, true), s.touch(tx, who.Project, who.Member))
}

// release ends a pause and a problem. Only force ends a delay that is still running.
func release(tx *store.Tx, a id.Agent, force bool) error {
	if _, err := tx.Exec(`UPDATE loops SET paused=0, problem='' WHERE agent=?`, a); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM waits WHERE agent=? AND (due<0 OR ?)`, a, force); err != nil || !force {
		return err
	}
	_, err := tx.Exec(`UPDATE repairs SET due=0, attempts=0 WHERE run IN (SELECT run FROM turns WHERE agent=? AND state IN ('active', 'uncertain') AND state='uncertain')`, a)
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

func runs(rows *sql.Rows, err error) ([]id.Run, error) { return ids[id.Run](rows, err) }

func ids[T ~string](rows *sql.Rows, err error) (all []T, _ error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var x T
		if err := rows.Scan(&x); err != nil {
			return nil, err
		}
		all = append(all, x)
	}
	return all, rows.Err()
}

// GrantsChanged cancels the running turns of these agents that the new grants no
// longer allow, and gives agents that were stopped by the old ones another chance. An
// agent that would only stop in the same way again stays as it is. Call it in the
// transaction that changes the grants.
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
	stopped, err := ids[id.Agent](tx.Query(`SELECT agent FROM loops WHERE problem IN (?, ?) AND agent IN (SELECT value FROM json_each(?))`, SelectionDenied, ModelUnavailable, string(list)))
	if err != nil {
		return err
	}
	for _, a := range stopped {
		c, _, err := team.AgentChoice(tx, a)
		if err != nil {
			return err
		}
		if !after.Allows(c) || accounts.SameRule(before[c.Account][c.Model], after[c.Account][c.Model]) {
			continue
		}
		if _, err := tx.Exec(`UPDATE loops SET problem='' WHERE agent=?`, a); err != nil {
			return err
		}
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

// Unsettled says whether one of these agents has a turn of which nobody knows yet how
// it ended. Its choice must stay until that is settled.
func Unsettled(tx *store.Tx, agents []id.Agent) (open bool, err error) {
	list, err := json.Marshal(agents)
	if err != nil {
		return false, err
	}
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM turns WHERE state IN ('active', 'uncertain') AND state='uncertain'
 AND agent IN (SELECT value FROM json_each(?)))`, string(list)).Scan(&open)
	return open, err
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
	Checking     Phase = "checking" // Whether a limit is over.
)

func (s *Service) setPhase(slot *slot, p Phase) {
	s.mu.Lock()
	changed, project, member := slot.phase != p, slot.project, slot.member
	if changed {
		slot.phase, slot.since = p, time.Now()
	}
	s.mu.Unlock()
	if changed {
		s.hint(project, member)
	}
}

// show makes the screens of a member follow what is done for an agent.
func (s *Service) show(slot *slot, p id.Project, m id.Member) {
	s.mu.Lock()
	slot.project, slot.member = p, m
	s.mu.Unlock()
	s.hint(p, m)
}

// hint announces a phase. Phases are only in memory, and change too often to store.
func (s *Service) hint(p id.Project, m id.Member) {
	if m != "" {
		s.log.HintMember(p, m)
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
	Stuck    bool            // Core cannot settle that turn, and is not looking at it now. See Abandon.
	Problem  Problem
	Refusal  provider.Refusal // Only with AuthenticationRequired, if a new login would not help.
	Waiting  Reason           // It continues by itself, unless this is Ready. Empty while it is paused.
	Inputs   int              // Waiting for a turn.

	Until      time.Time // When it can continue, such as the reset of a limit. Zero if nobody knows.
	Recovering time.Time // Since when Core looks at the uncertain turn. Zero if it does not right now.
	NextCheck  time.Time // When it tries again. At a limit this asks first whether it is over.
	WaitReason string    // The kind of limit: usage, rate or spend.
}

// Status returns the state of each agent that exists.
func (s *Service) Status(tx *store.Tx, ids []id.Agent) (map[id.Agent]Status, error) {
	out := make(map[id.Agent]Status, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	active, err := team.AgentStates(tx, ids)
	if err != nil || len(active) == 0 {
		return out, err
	}
	existing := make([]id.Agent, 0, len(active))
	for a := range active {
		existing = append(existing, a)
	}
	list, err := json.Marshal(existing)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(`SELECT a.value, coalesce(l.paused, 0), coalesce(l.problem, ''), coalesce(l.refusal, ''), coalesce(w.reason, ''), coalesce(w.due, 0), coalesce(w.kind, ''), coalesce(w.reset, 0),
 coalesce(t.run, ''), coalesce(t.state, ''), coalesce(t.account, ''), coalesce(t.model, ''), coalesce(t.reasoning, ''), coalesce(t.persistent, 0), coalesce(r.due, 0), coalesce(r.attempts, 0),
 (SELECT count(*) FROM inputs i WHERE i.agent=a.value AND i.run IS NULL)
 FROM json_each(?) a LEFT JOIN loops l ON l.agent=a.value LEFT JOIN waits w ON w.agent=a.value
 LEFT JOIN turns t ON t.agent=a.value AND t.state IN ('active', 'uncertain') LEFT JOIN repairs r ON r.run=t.run`, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type row struct {
		agent       id.Agent
		st          Status
		paused      bool
		state, kind string
		due, reset  int64
		repair      int64
		tries       int
		at          ended
	}
	scanned := make([]row, 0, len(existing))
	for rows.Next() {
		r := row{st: Status{Activity: Idle}}
		if err := rows.Scan(&r.agent, &r.paused, &r.st.Problem, &r.st.Refusal, &r.st.Waiting, &r.due, &r.kind, &r.reset,
			&r.st.Run, &r.state, &r.st.Choice.Account, &r.st.Choice.Model, &r.st.Choice.Reasoning, &r.st.Choice.Persistent,
			&r.repair, &r.tries, &r.st.Inputs); err != nil {
			return nil, err
		}
		scanned = append(scanned, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	s.mu.Lock()
	for i := range scanned {
		r := &scanned[i]
		at := s.ended[r.agent]
		if at.run == "" || at.run != r.st.Run {
			at = ended{}
			if slot := s.slots[r.agent]; slot != nil {
				at.phase, at.since = slot.phase, slot.since
			}
		}
		r.at = at
	}
	s.mu.Unlock()

	now := time.Now().UnixMilli()
	for _, r := range scanned {
		st, due := r.st, r.due
		if r.at.phase != "" && r.at.phase != Recovering && r.at.phase != Checking {
			st.Activity, st.Phase, st.Since = Working, r.at.phase, r.at.since
		}
		if r.at.phase == Recovering && r.state == "uncertain" {
			st.Recovering = r.at.since
		}
		st.Stuck = r.at.phase == "" && hopeless(r.state, r.tries)
		switch {
		case r.state == "uncertain" && st.Phase == "" && st.Problem == "":
			st.Problem, st.Waiting, due = ReconciliationRequired, Recovery, r.repair
		case st.Problem != "":
			st.Waiting = ""
		case due == 0, st.Waiting == Failure && due <= now:
			st.Waiting = "" // It may start again. The row only counts the attempts.
		case due < 0:
			st.Waiting = Ready
		case st.Waiting == Limit:
			st.Problem, st.WaitReason = LimitReached, r.kind
		}
		if st.Problem != AuthenticationRequired {
			st.Refusal = "" // Left from an earlier problem.
		}
		if st.Paused = r.paused; r.paused {
			st.Activity, st.Waiting = Paused, ""
		}
		if st.Waiting != "" && due > now {
			st.NextCheck = moment(due)
			if st.Waiting != Limit || r.reset > now {
				st.Until = st.NextCheck
			}
		}
		if !active[r.agent] {
			st.Activity = Archived
		}
		out[r.agent] = st
	}
	return out, nil
}
