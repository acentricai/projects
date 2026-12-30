package loop

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// turn is one run of an agent and the session it runs in.
type turn struct {
	team.Subject
	run     id.Run
	session string
	choice  accounts.Choice // As checked, see accounts.Sessions.
}

func (t turn) owner() accounts.Owner {
	return accounts.Owner{Project: t.Project, Member: t.Member, Agent: t.Agent}
}

func (t turn) operation() accounts.Operation {
	return accounts.Operation{Choice: t.choice, Session: t.session, Run: t.run}
}

func (s *Service) touch(tx *store.Tx, m id.Member) error {
	tx.AfterCommit(s.signal)
	return s.log.Touch(tx, events.Member, string(m))
}

// work records that an agent is busy, which is while its turn is active. A turn
// that is being recovered is not work, because it can wait for a person.
func (s *Service) work(tx *store.Tx, who team.Subject, busy bool) error {
	return errors.Join(s.log.SetWork(tx, who.Project, who.Member, "loop:"+string(who.Agent), busy), s.touch(tx, who.Member))
}

// begin stores a turn with its first message before the provider is called. Every
// attempt has a new run, so an existing one never allows a second call.
func (s *Service) begin(tx *store.Tx, a admission, t turn, b batch) error {
	if err := ready(tx, t.Agent); err != nil {
		return err
	}
	if _, _, revision, err := team.Assignment(tx, t.Agent); err != nil {
		return err
	} else if revision != a.revision {
		return errChanged
	}
	c := t.choice
	account, err := accounts.Get(tx, c.Account)
	if err != nil {
		return err
	}
	err = changed(1)(tx.Exec(`INSERT INTO turns(run, agent, session, provider, account, model, reasoning, persistent, state)
 VALUES(?, ?, ?, ?, ?, ?, ?, ?, 'active') ON CONFLICT DO NOTHING`, t.run, t.Agent, t.session, account.Provider, c.Account, c.Model, c.Reasoning, c.Persistent))
	if err != nil {
		return err
	}
	if err := b.bind(tx, t.Agent, t.run, ""); err != nil {
		return err
	}
	first := provider.Event{RunID: string(t.run), Item: provider.UserMessage{Text: b.text, ImageDigest: b.digest}}
	if err := insertEvent(tx, t.Agent, first, b); err != nil {
		return err
	}
	if err := accounts.BeginUsage(tx, t.owner(), t.operation()); err != nil {
		return err
	}
	return s.work(tx, t.Subject, true)
}

// ready reports errChanged for an agent that must not start a turn now.
func ready(tx *store.Tx, a id.Agent) error {
	var unsettled, stopped bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM turns WHERE agent=?1 AND state IN ('active', 'uncertain')),
 EXISTS(SELECT 1 FROM loops WHERE agent=?1 AND (paused OR problem<>'')) OR EXISTS(SELECT 1 FROM waits WHERE agent=?1 AND (due>?2 OR reason='limit' AND due<>0))`,
		a, time.Now().UnixMilli()).Scan(&unsettled, &stopped)
	switch {
	case err != nil:
		return err
	case unsettled:
		return ErrUnsettled
	case stopped:
		return errChanged
	}
	return active(tx, a)
}

func active(tx *store.Tx, a id.Agent) error {
	if on, err := team.Active(tx, []id.Agent{a}); err != nil || len(on) == 0 {
		return errors.Join(errChanged, err)
	}
	return nil
}

// bindSteer ties inputs to the exact attempt before they are sent into it. The
// result of a tool can still be recorded before the message. A choice that was
// saved after the turn began keeps new inputs for the next turn.
func bindSteer(tx *store.Tx, t turn, saved accounts.Choice, ref provider.RunRef, b batch) error {
	if now, _, _, err := team.Assignment(tx, t.Agent); err != nil {
		return err
	} else if now != saved {
		return errChanged
	}
	var paused, open, busy bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM loops WHERE agent=? AND paused),
 EXISTS(SELECT 1 FROM turns WHERE run=? AND session=? AND state='active'),
 EXISTS(SELECT 1 FROM inputs i WHERE i.run=? AND i.attempt IS NOT NULL AND (i.attempt<>? OR i.rejected=0
 AND NOT EXISTS(SELECT 1 FROM transcript e WHERE e.run=i.run AND e.head=i.head)))`,
		t.Agent, ref.RunID, ref.SessionID, ref.RunID, ref.AttemptID).Scan(&paused, &open, &busy)
	switch {
	case err != nil:
		return err
	case paused:
		return errChanged
	case !open || busy || ref.AttemptID == "":
		return ErrConflict
	}
	if err := active(tx, t.Agent); err != nil {
		return err
	}
	return b.bind(tx, t.Agent, t.run, ref.AttemptID)
}

const unrecorded = ` AND NOT EXISTS(SELECT 1 FROM transcript e WHERE e.run=inputs.run AND e.head=inputs.head)`

// unsent releases a steer that provably never left Core.
func unsent(tx *store.Tx, run id.Run, attempt, head string) error {
	return some(tx.Exec(`UPDATE inputs SET run=NULL, head=NULL, attempt=NULL WHERE run=? AND attempt=? AND head=?`+unrecorded, run, attempt, head))
}

// reject notes that the provider definitely refused a steer. It stays bound until
// the turn ends, so that nobody sends it to this attempt again.
func reject(tx *store.Tx, run id.Run, r provider.SteerReceipt) error {
	if r.State != provider.SteerRejected || r.AttemptID == "" {
		return ErrConflict
	}
	return some(tx.Exec(`UPDATE inputs SET rejected=1 WHERE run=? AND attempt=? AND head=?`+unrecorded, run, r.AttemptID, r.MessageID))
}

func some(r sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 0 {
		return errors.Join(ErrConflict, err)
	}
	return nil
}

// insertEvent adds to the transcript. The batch is empty unless the event is a
// message made of inputs.
func insertEvent(tx *store.Tx, a id.Agent, e provider.Event, b batch) error {
	body, err := json.Marshal(e)
	if err != nil {
		return errors.Join(ErrConflict, err)
	}
	var head, origins any
	if !b.empty() {
		list, err := json.Marshal(b.origins)
		if err != nil {
			return err
		}
		head, origins = b.head(), string(list)
	}
	_, err = tx.Exec(`INSERT INTO transcript(agent, run, sequence, at, event, head, origins) VALUES(?, ?, ?, ?, ?, ?, ?)`,
		a, e.RunID, e.Sequence, time.Now().UnixMilli(), string(body), head, origins)
	return err
}

// record stores an event of a running turn. The provider may repeat one if it did
// not see the answer. Steered is the message now on its way, if any.
func record(tx *store.Tx, a id.Agent, e provider.Event, steered batch) error {
	if e.Sequence == 0 || e.Sequence > math.MaxInt64 {
		return ErrConflict
	}
	var state string
	var last uint64
	err := tx.QueryRow(`SELECT t.state, max(e.sequence) FROM turns t JOIN transcript e ON e.run=t.run WHERE t.run=? AND t.agent=? GROUP BY t.run`, e.RunID, a).Scan(&state, &last)
	if err != nil {
		return errors.Join(ErrConflict, err)
	}
	if e.Sequence <= last {
		var have string
		if err := tx.QueryRow(`SELECT event FROM transcript WHERE run=? AND sequence=?`, e.RunID, e.Sequence).Scan(&have); err != nil {
			return err
		}
		if body, err := json.Marshal(e); err != nil || string(body) != have {
			return errors.Join(ErrConflict, err)
		}
		return nil
	}
	if e.Sequence != last+1 || state != "active" {
		return ErrConflict
	}
	item, ok := e.Item.(provider.SteerMessage)
	if !ok {
		return insertEvent(tx, a, e, batch{})
	}
	var bound bool
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM inputs WHERE run=? AND head=? AND attempt IS NOT NULL AND rejected=0`+unrecorded+`)`, e.RunID, item.MessageID).Scan(&bound)
	if err != nil {
		return err
	}
	if !bound || steered.empty() || steered.head() != item.MessageID || steered.text != item.Text || steered.digest != item.ImageDigest {
		return ErrConflict
	}
	return insertEvent(tx, a, e, steered)
}

// uncertain keeps a turn until it is known how it ended. Only a verified commit or
// a rollback releases its agent.
func (s *Service) uncertain(tx *store.Tx, t turn) error {
	if err := changed(1)(tx.Exec(`UPDATE turns SET state='uncertain' WHERE run=? AND state IN ('active', 'uncertain')`, t.run)); err != nil {
		return err
	}
	return s.work(tx, t.Subject, false)
}

// commit closes a turn with the checkpoint of the provider. That the provider
// accepted something is not enough: every steer that it lists needs its event here.
func (s *Service) commit(tx *store.Tx, t turn, c provider.RunCheckpoint) error {
	if c.RunID != string(t.run) || c.FinalSequence == 0 || c.FinalSequence > math.MaxInt64 {
		return ErrConflict
	}
	var state string
	var final uint64
	if err := tx.QueryRow(`SELECT state, coalesce(final, 0) FROM turns WHERE run=? AND agent=? AND session=?`, t.run, t.Agent, t.session).Scan(&state, &final); err != nil {
		return errors.Join(ErrConflict, err)
	}
	outcome := "committed"
	if c.Adopted {
		outcome = "adopted"
	}
	if state == outcome && final == c.FinalSequence {
		return nil
	}
	if state != "active" && state != "uncertain" {
		return ErrConflict
	}
	if err := validate(tx, t.run, c); err != nil {
		return err
	}
	if err := accounts.FinishUsage(tx, t.operation(), c.Usage); err != nil {
		return err
	}
	for _, step := range []struct {
		query string
		args  []any
	}{
		{`UPDATE inputs SET run=NULL, head=NULL, attempt=NULL, rejected=0 WHERE run=? AND rejected=1`, []any{t.run}},
		// From here on the session of the provider has the images.
		{`UPDATE inputs SET images=NULL WHERE run=? AND images IS NOT NULL`, []any{t.run}},
		{`UPDATE turns SET state=?, final=? WHERE run=?`, []any{outcome, c.FinalSequence, t.run}},
		{`DELETE FROM repairs WHERE run=?`, []any{t.run}},
		{`DELETE FROM waits WHERE agent=?`, []any{t.Agent}},
		{`UPDATE loops SET problem='', progress='' WHERE agent=?`, []any{t.Agent}},
	} {
		if _, err := tx.Exec(step.query, step.args...); err != nil {
			return err
		}
	}
	if err := s.archiveCompacted(tx, t.run); err != nil {
		return err
	}
	s.end(tx, t)
	return s.work(tx, t.Subject, false)
}

// unlisted releases the steers that a checkpoint does not mention. The provider notes
// each one before it sends it, and lists all of them. So these were never sent: Core
// stopped, or could not store that, after it had bound them. They wait for the next turn.
func unlisted(tx *store.Tx, run id.Run, listed map[string]provider.SteerReceipt) error {
	open, err := readAttempts(tx, run, ` AND rejected=0`+unrecorded)
	if err != nil {
		return err
	}
	for head, attempt := range open {
		if _, ok := listed[head]; !ok {
			if err := unsent(tx, run, attempt, head); err != nil {
				return err
			}
		}
	}
	return nil
}

// validate compares the transcript with a checkpoint.
func validate(tx *store.Tx, run id.Run, c provider.RunCheckpoint) error {
	receipts := map[string]provider.SteerReceipt{}
	for _, r := range c.Steers {
		if _, twice := receipts[r.MessageID]; twice || r.AttemptID == "" || r.MessageID == "" {
			return ErrConflict
		}
		switch r.State {
		case provider.SteerRecorded:
			receipts[r.MessageID] = r
		case provider.SteerRejected:
			if err := reject(tx, run, r); err != nil {
				return err
			}
			receipts[r.MessageID] = r
		default:
			return ErrUnsettled
		}
	}
	if err := unlisted(tx, run, receipts); err != nil {
		return err
	}
	var missing bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM inputs WHERE run=? AND rejected=0`+unrecorded+`)`, run).Scan(&missing); err != nil {
		return err
	}
	if missing {
		return ErrUnsettled
	}
	events, err := readEvents(tx, run)
	if err != nil {
		return err
	}
	attempts, err := readAttempts(tx, run, "")
	if err != nil {
		return err
	}
	open := map[string]bool{} // By tool call. False once it has a result.
	final := false
	for _, e := range events {
		switch v := e.Item.(type) {
		case provider.SteerMessage:
			r := receipts[v.MessageID]
			if r.State != provider.SteerRecorded || r.AttemptID != attempts[v.MessageID] || e.Sequence >= c.FinalSequence {
				return ErrConflict
			}
			delete(receipts, v.MessageID)
		case provider.ToolCall:
			if _, twice := open[v.ID]; twice {
				return ErrConflict
			}
			open[v.ID] = true
		case provider.ToolFinished:
			if !open[v.CallID] {
				return ErrConflict
			}
			open[v.CallID] = false
		case provider.AssistantMessage:
			final = final || e.Sequence == c.FinalSequence
		}
	}
	for _, r := range receipts {
		if r.State != provider.SteerRejected {
			return ErrUnsettled // Recorded there, but not here.
		}
	}
	for _, o := range open {
		if o {
			return ErrUnsettled
		}
	}
	if !final {
		return ErrUnsettled
	}
	return nil
}

// readAttempts returns the attempt that each steer of a turn is bound to, by its head.
func readAttempts(tx *store.Tx, run id.Run, which string) (map[string]string, error) {
	rows, err := tx.Query(`SELECT head, attempt FROM inputs WHERE run=? AND key=head AND attempt IS NOT NULL`+which, run)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var head, attempt string
		if err := rows.Scan(&head, &attempt); err != nil {
			return nil, err
		}
		out[head] = attempt
	}
	return out, rows.Err()
}

func readEvents(tx *store.Tx, run id.Run) ([]provider.Event, error) {
	rows, err := tx.Query(`SELECT event FROM transcript WHERE run=? ORDER BY sequence`, run)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []provider.Event
	for rows.Next() {
		var body string
		var e provider.Event
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(body), &e); err != nil {
			return nil, err
		}
		if e.RunID != string(run) || e.Sequence != uint64(len(out)) {
			return nil, ErrConflict
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// rollback releases a turn that the provider will not remember. Its inputs wait
// again. The transcript keeps what happened, and the next turn is told. Call it
// only after looking at the effects of open tool calls, see undo.
func (s *Service) rollback(tx *store.Tx, t turn, found map[string]Evidence) error {
	if err := changed(1)(tx.Exec(`UPDATE turns SET state='rolled_back' WHERE run=? AND state='uncertain'`, t.run)); err != nil {
		return err
	}
	if err := rememberProgress(tx, t.Agent, t.run, found); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM repairs WHERE run=?`, t.run); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE inputs SET run=NULL, head=NULL, attempt=NULL, rejected=0 WHERE run=?`, t.run); err != nil {
		return err
	}
	if err := accounts.DiscardUsage(tx, t.operation()); err != nil {
		return err
	}
	s.end(tx, t)
	return s.touch(tx, t.Member)
}

func (s *Service) end(tx *store.Tx, t turn) {
	tx.AfterCommit(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if slot := s.slots[t.Agent]; slot != nil {
			s.ended[t.Agent] = ended{t.run, slot.phase, slot.since}
		}
	})
}
