package loop

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

const settleTime = 45 * time.Second

// admission is an agent as it was when its turn was prepared.
type admission struct {
	team.Subject
	choice       accounts.Choice // As saved. The account may make it more precise.
	grants       accounts.Grants
	revision     int64
	instructions string
}

func (s *Service) admit(ctx context.Context, agent id.Agent) (a admission, err error) {
	err = s.db.Read(ctx, func(tx *store.Tx) error {
		if err := ready(tx, agent); err != nil {
			return err
		}
		if a.Subject, err = team.Find(tx, agent); err != nil {
			return err
		}
		if a.choice, a.grants, a.revision, err = team.Assignment(tx, agent); err != nil {
			return err
		}
		var sandbox bool
		var places []team.PlaceSummary
		if s.Environment != nil {
			sandbox, places, err = s.Environment(tx, a.Subject)
			if err != nil {
				return err
			}
		}
		a.instructions, err = team.Instructions(tx, a.Subject, time.Now(), sandbox, places...)
		return err
	})
	return a, err
}

// plan is a turn that is ready to be stored and sent.
type plan struct {
	turn    turn
	batch   batch
	session provider.Session
	handoff *provider.Handoff // What the session does not know yet, if the conversation moves there.
}

// prepare combines the waiting inputs and opens the conversation they belong to.
func (s *Service) prepare(ctx context.Context, a admission, p accounts.Sessions) (plan, error) {
	choice := p.Choice()
	out := plan{turn: turn{Subject: a.Subject, run: id.New[id.Run](), choice: choice}}
	var last string
	var account id.Account
	var model string
	var lost bool // The session may contain a turn that was abandoned.
	err := s.db.Read(ctx, func(tx *store.Tx) (err error) {
		if out.batch, err = load(tx, a.Agent, true); err != nil {
			return err
		}
		// The newest turn that the conversation remembers. If there is none, its
		// session may still be empty and usable.
		err = tx.QueryRow(`SELECT session, iif(state='rolled_back', '', run), account, model, session IN (SELECT session FROM turns WHERE abandoned=1) FROM turns
 WHERE number=coalesce((SELECT max(number) FROM turns WHERE agent=?1 AND state<>'rolled_back'), (SELECT max(number) FROM turns WHERE agent=?1))`,
			a.Agent).Scan(&out.turn.session, &last, &account, &model, &lost)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil || out.batch.empty() {
		return out, err
	}
	// The lease adds the model and its settings.
	want := provider.SessionConfig{Instructions: a.instructions, Tools: s.tools.Definitions(a.Subject)}
	if !lost && account == choice.Account && model == choice.Model {
		out.session, err = reopen(ctx, p, out.turn.session, last, want)
		if err == nil || !errors.Is(err, errTools) {
			return out, err
		}
	}
	if last != "" {
		return out, s.transfer(ctx, a, p, want, &out)
	}
	out.turn.session = "session-" + rand.Text()
	want.ID = out.turn.session
	out.session, err = p.Create(ctx, want)
	fault.Point("loop/prepare/after-create")
	return out, err
}

// reopen continues a session only where Core committed it last. The tools are part
// of the conversation, as the model is. The rest can change between turns.
func reopen(ctx context.Context, p accounts.Sessions, session, last string, want provider.SessionConfig) (provider.Session, error) {
	s, err := p.Open(ctx, session)
	if err != nil {
		return nil, err
	}
	have, err := s.Config(ctx)
	if err != nil {
		return nil, err
	}
	st, err := s.Status(ctx)
	if err != nil && !errors.Is(err, provider.ErrSessionNotFound) {
		return nil, err
	}
	committed := ""
	if st.LastCommitted != nil {
		committed = st.LastCommitted.RunID
	}
	if st.Interrupted != nil || st.State == provider.SessionRecoveryRequired || committed != last {
		return nil, ErrUnsettled
	}
	if !slices.EqualFunc(have.Tools, want.Tools, sameTool) {
		return nil, errTools
	}
	if have.Instructions != want.Instructions {
		if err := s.UpdateInstructions(ctx, want.Instructions); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// settle finds out how a turn ended, after its last callback and while the account
// is still lent. A cancel can come just after the provider has committed, and then
// the commit counts. It returns nil if nothing more has to be done about the turn,
// ErrUnsettled if only recovery can tell, and otherwise the reason of a failure
// that left the conversation as it was before.
func (s *Service) settle(parent context.Context, t turn, saved accounts.Choice, session accounts.Repair, failure error, stopped bool, returned map[string]Evidence) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), settleTime)
	defer cancel()
	st, statusErr := session.Status(ctx)
	fault.Point("loop/settle/after-status")
	if statusErr == nil && st.LastCommitted != nil && st.LastCommitted.RunID == string(t.run) {
		err := s.db.Write(ctx, func(tx *store.Tx) error { return s.commit(tx, t, *st.LastCommitted) })
		if err == nil {
			fault.Point("loop/settle/after-commit")
			return nil
		}
		return errors.Join(ErrUnsettled, err, failure, s.db.Write(ctx, func(tx *store.Tx) error { return s.uncertain(tx, t) }))
	}
	limit, limited := errors.AsType[*provider.LimitError](failure)
	err := s.db.Write(ctx, func(tx *store.Tx) error {
		if limited {
			// Together, or the inputs would be sent into the same limit again.
			if err := s.hold(tx, t.Subject, saved, limit); err != nil {
				return err
			}
		}
		return s.uncertain(tx, t)
	})
	if err != nil {
		return errors.Join(ErrUnsettled, failure, err)
	}
	fault.Point("loop/settle/after-uncertain")
	if statusErr != nil && !errors.Is(statusErr, provider.ErrSessionNotFound) {
		return errors.Join(ErrUnsettled, failure, statusErr)
	}
	// Roll back at once only what was stopped on purpose, or refused.
	expected := stopped || limited
	if i := st.Interrupted; i != nil {
		if i.RunID != string(t.run) || !expected {
			return errors.Join(ErrUnsettled, failure)
		}
	} else if st.State == provider.SessionRecoveryRequired || failure == nil || errors.Is(failure, provider.ErrSessionLost) {
		return errors.Join(ErrUnsettled, failure)
	}
	if err := s.undo(ctx, t, session, st.Interrupted != nil, returned); err != nil {
		return errors.Join(ErrUnsettled, err, failure)
	}
	if expected {
		return nil
	}
	return failure
}

// undo rolls a turn back, at the provider first if it still has the turn. It does
// not undo anything that tools did. The intention is stored before, so that a crash
// between the two steps can be told from an unexplained loss.
func (s *Service) undo(ctx context.Context, t turn, session accounts.Repair, native bool, returned map[string]Evidence) error {
	if native {
		err := s.db.Write(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO repairs(run, rollback) VALUES(?, 1) ON CONFLICT(run) DO UPDATE SET rollback=1`, t.run)
			return err
		})
		if err != nil {
			return err
		}
		fault.Point("loop/undo/after-intent")
		if err := session.Rollback(ctx); err != nil {
			return err
		}
		fault.Point("loop/undo/after-provider")
	}
	found, err := s.evidence(ctx, t, returned)
	if err != nil {
		return err
	}
	err = s.db.Write(ctx, func(tx *store.Tx) error { return s.rollback(tx, t, found) })
	if err == nil {
		fault.Point("loop/undo/after-save")
	}
	return err
}

// evidence looks for what became of the tool calls without a result.
func (s *Service) evidence(ctx context.Context, t turn, returned map[string]Evidence) (map[string]Evidence, error) {
	var events []provider.Event
	if err := s.db.Read(ctx, func(tx *store.Tx) (err error) { events, err = readEvents(tx, t.run); return err }); err != nil {
		return nil, err
	}
	found := map[string]Evidence{}
	for _, c := range openCalls(events) {
		found[c.ID] = returned[c.ID]
		if found[c.ID] != "" {
			continue
		}
		e, err := s.tools.Evidence(ctx, Attempt{t.Subject, t.run}, c)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil {
			found[c.ID] = e
		} // Otherwise the model learns that the outcome is unknown.
	}
	return found, nil
}
