package loop

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

const probeTime = 90 * time.Second

func readTurn(tx *store.Tx, run id.Run) (turn, error) {
	t := turn{run: run}
	var agent id.Agent
	c := &t.choice
	err := tx.QueryRow(`SELECT agent, session, account, model, reasoning, persistent FROM turns WHERE run=?`, run).
		Scan(&agent, &t.session, &c.Account, &c.Model, &c.Reasoning, &c.Persistent)
	if err != nil {
		return t, err
	}
	t.Subject, err = team.Find(tx, agent)
	return t, err
}

// recover looks at the session of an uncertain turn. This also works if the agent
// is paused or may no longer use the model, because nothing here can run a model
// or a tool.
func (s *Service) recover(ctx context.Context, run id.Run, slot *slot) error {
	var t turn
	var open bool
	// Serialize with CheckDeleting. A stale scan can take the slot after a
	// deletion checks it; under the writer it then finds no turn to recover.
	// It can also come after somebody has abandoned the turn.
	err := s.db.Write(ctx, func(tx *store.Tx) (err error) {
		if t, err = readTurn(tx, run); err != nil {
			return err
		}
		return tx.QueryRow(`SELECT state='uncertain' FROM turns WHERE run=?`, run).Scan(&open)
	})
	if errors.Is(err, sql.ErrNoRows) || err == nil && !open {
		return nil
	}
	if err != nil {
		return err
	}
	s.show(slot, t.Project, t.Member) // Also for a subagent, because it may be stuck afterwards.
	probe, cancel := context.WithTimeout(ctx, probeTime)
	defer cancel()
	failure := s.accounts.WithRecovery(probe, t.choice.Account, t.session, func(ctx context.Context, session accounts.Repair) error {
		return s.reconcile(ctx, t, session)
	})
	if failure == nil || ctx.Err() != nil {
		return nil
	}
	return s.save(ctx, func(tx *store.Tx) error {
		// The answer may be lost although the turn is settled.
		if open, err := unsettled(tx, t.Agent); err != nil || !open {
			return err
		}
		var attempts int
		var stopped bool
		if err := tx.QueryRow(`SELECT (SELECT coalesce(max(attempts), 0) FROM repairs WHERE run=?), EXISTS(SELECT 1 FROM loops WHERE agent=? AND problem<>'')`, run, t.Agent).Scan(&attempts, &stopped); err != nil {
			return err
		}
		next, delay := attempts+1, backoff(failureDelay, attempts)
		if errors.Is(failure, accounts.ErrBusy) {
			next, delay = attempts, busyDelay // It has not looked at the turn.
		}
		due := time.Now().Add(delay).UnixMilli()
		refused := errors.Is(failure, provider.ErrLoginRefused)
		answered := !transient(failure) && (!refused || next >= triesBeforeStuck) && !errors.Is(failure, provider.ErrRecoveryChanged) && !errors.Is(failure, provider.ErrNoRecoveryRequired)
		if answered {
			// More tries are no use until somebody acts, also after a restart.
			next, due = max(next, triesBeforeStuck), 0
		}
		if _, err := tx.Exec(`INSERT INTO repairs(run, due, attempts) VALUES(?, ?, ?) ON CONFLICT(run) DO UPDATE SET due=excluded.due, attempts=excluded.attempts`, run, due, next); err != nil {
			return err
		}
		if !answered || stopped {
			return s.touch(tx, t.Project, t.Member) // An earlier problem says more, see failed.
		}
		if permanent(failure) || refused {
			if same, err := keepsAccount(tx, t.Agent, t.choice); err != nil {
				return err
			} else if same {
				return s.halt(tx, t.Subject, problemOf(failure), refusalOf(failure))
			}
		}
		return s.halt(tx, t.Subject, ReconciliationRequired, "")
	})
}

func unsettled(tx *store.Tx, a id.Agent) (open bool, err error) {
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM turns WHERE agent=? AND state IN ('active', 'uncertain') AND state='uncertain')`, a).Scan(&open)
	return open, err
}

// reconcile settles an uncertain turn from the evidence of the provider. It
// commits what was committed, completes what verifiably finished, and rolls back
// what the provider allows. Anything unexplained stays uncertain.
func (s *Service) reconcile(ctx context.Context, t turn, session accounts.Repair) error {
	var last string
	var rolling bool
	var events []provider.Event
	err := s.db.Read(ctx, func(tx *store.Tx) error {
		var state string
		if err := tx.QueryRow(`SELECT state, EXISTS(SELECT 1 FROM repairs WHERE run=turns.run AND rollback=1) FROM turns WHERE run=?`, t.run).Scan(&state, &rolling); err != nil {
			return err
		}
		if state != "uncertain" {
			return ErrConflict
		}
		err := tx.QueryRow(`SELECT run FROM turns WHERE agent=? AND account=? AND session=? AND state IN ('committed', 'adopted') ORDER BY number DESC LIMIT 1`,
			t.Agent, t.choice.Account, t.session).Scan(&last)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		events, err = readEvents(tx, t.run)
		return err
	})
	if err != nil {
		return err
	}
	if len(events) == 0 {
		return ErrUnsettled
	}
	config, err := session.Config(ctx)
	if err != nil {
		return err
	}
	if config.ID != t.session || config.Model != t.choice.Model {
		return ErrConflict
	}
	st, err := session.Status(ctx)
	if errors.Is(err, provider.ErrSessionNotFound) && last == "" {
		// After the rollback of its first turn a session has nothing to report.
		st, err = provider.SessionStatus{SessionID: t.session, State: provider.SessionIdle}, nil
	}
	if err != nil {
		return err
	}
	if st.SessionID != t.session {
		return ErrConflict
	}
	committed := ""
	if st.LastCommitted != nil {
		committed = st.LastCommitted.RunID
	}
	if committed == string(t.run) {
		if st.Interrupted != nil || st.State != provider.SessionIdle {
			return ErrConflict
		}
		return s.db.Write(ctx, func(tx *store.Tx) error { return s.commit(tx, t, *st.LastCommitted) })
	}
	if committed != last {
		return ErrConflict
	}
	switch st.State {
	case provider.SessionIdle:
		// The provider is where it was before the turn. That explains a turn which
		// was stored but not sent, and one that was being rolled back. It does not
		// explain a turn with events.
		if st.Interrupted != nil || !rolling && len(events) != 1 {
			return ErrConflict
		}
		return s.undo(ctx, t, session, false, nil)
	case provider.SessionRecoveryRequired:
		if st.Interrupted == nil || st.Interrupted.RunID != string(t.run) {
			return ErrConflict
		}
		if !rolling {
			report, err := session.InspectRecovery(ctx)
			switch {
			case err != nil:
				return err
			case report.RunID != string(t.run):
				return ErrConflict
			case report.CanAdopt:
				if report.NativeState != provider.NativeRunCompleted || report.ItemsPartial || report.EvidenceID == "" {
					return ErrConflict // Internally inconsistent provider evidence.
				}
				ack, err := s.review(ctx, t, events, report)
				if err == nil {
					// Never roll back on a lost reply. The provider may have committed.
					return s.adopt(ctx, t, session, ack)
				}
				// A disagreement before adoption does not invalidate a verified
				// rollback point. Do not mask a database or cancellation error.
				if !report.CanRollback || (err != ErrConflict && err != ErrUnsettled) {
					return err
				}
			case !report.CanRollback:
				return ErrUnsettled
			}
		}
		return s.undo(ctx, t, session, true, nil)
	}
	return provider.ErrSessionBusy
}

// review checks the evidence before asking the provider to commit. Only the
// last message may be missing here. Never invent a tool result or a steer.
func (s *Service) review(ctx context.Context, t turn, events []provider.Event, report provider.RecoveryReport) (provider.Adoption, error) {
	var ack provider.Adoption
	n := len(report.Items)
	if n < 2 {
		return ack, ErrConflict
	}
	answer, ok := report.Items[n-1].(provider.AssistantMessage)
	if !ok || answer.Text == "" || !matches(events, report.Items) {
		return ack, ErrConflict
	}
	c := provider.RunCheckpoint{RunID: string(t.run), FinalSequence: uint64(n - 1), Steers: report.Steers}
	err := s.db.Write(ctx, func(tx *store.Tx) error {
		if len(events) == n-1 {
			if err := insertEvent(tx, t.Agent, provider.Event{RunID: c.RunID, Sequence: c.FinalSequence, Item: answer}, batch{}); err != nil {
				return err
			}
		}
		return validate(tx, t.run, c)
	})
	if err != nil {
		return ack, err
	}
	return provider.Adoption{RunID: c.RunID, FinalSequence: c.FinalSequence, EvidenceID: report.EvidenceID, Reconciled: true}, nil
}

func (s *Service) adopt(ctx context.Context, t turn, session accounts.Repair, ack provider.Adoption) error {
	fault.Point("loop/adopt/after-save")
	if _, err := session.Adopt(ctx, ack); err != nil {
		return err
	}
	fault.Point("loop/adopt/after-provider")
	st, err := session.Status(ctx)
	if err != nil {
		return err
	}
	if l := st.LastCommitted; st.SessionID != t.session || st.State != provider.SessionIdle || st.Interrupted != nil || l == nil || !l.Adopted || l.RunID != ack.RunID || l.FinalSequence != ack.FinalSequence {
		return ErrConflict
	}
	return s.db.Write(ctx, func(tx *store.Tx) error { return s.commit(tx, t, *st.LastCommitted) })
}
