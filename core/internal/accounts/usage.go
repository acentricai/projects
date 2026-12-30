package accounts

import (
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
)

var (
	ErrRecorded  = problem.Conflict.Errorf("the usage of this turn is already recorded")
	ErrPending   = problem.Conflict.Errorf("an earlier turn of this session is not settled")
	errOwner     = problem.Conflict.Errorf("the session belongs to another agent or model")
	errUsage     = problem.Conflict.Errorf("the usage of this turn differs from the record")
	errOperation = problem.Invalid.Errorf("a turn needs an owner, an account, a session, a run and a model")
)

// Owner is who a session works for. A subagent has sessions of its own, which
// count for its member.
type Owner struct {
	Project id.Project
	Member  id.Member
	Agent   id.Agent
}

func (o Owner) check() error {
	if o.Project == "" || o.Member == "" || o.Agent == "" {
		return errOperation
	}
	return nil
}

// Operation is one turn of a session.
type Operation struct {
	Choice  Choice // As in Sessions.Choice.
	Session string
	Run     id.Run
}

func (op Operation) key() key { return key{op.Choice.Account, op.Session} }

// BeginUsage expects the usage of a turn. Call it in the transaction of the turn's
// first record, before Run. It returns ErrRecorded for a turn that is finished and
// ErrPending while a turn of this session is not settled.
func BeginUsage(tx *store.Tx, o Owner, op Operation) error {
	if err := o.check(); err != nil {
		return err
	}
	if op.Choice.Account == "" || op.Choice.Model == "" || strings.TrimSpace(op.Session) == "" || op.Run == "" {
		return errOperation
	}
	a, err := Get(tx, op.Choice.Account)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO sessions(account, session, project, member, agent, model) VALUES(?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		a.ID, op.Session, o.Project, o.Member, o.Agent, op.Choice.Model); err != nil {
		return err
	}
	if err := checkOwner(tx, op.key(), o, op.Choice.Model); err != nil {
		return err
	}
	r, err := tx.Exec(`INSERT INTO usage(account, session, run, project, member, agent, provider, model, reasoning)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		a.ID, op.Session, op.Run, o.Project, o.Member, o.Agent, a.Provider, op.Choice.Model, op.Choice.Reasoning)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 1 {
		return err
	}
	var recorded bool
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM usage WHERE account=? AND session=? AND run=? AND completed_at IS NOT NULL)`,
		a.ID, op.Session, op.Run).Scan(&recorded)
	if err != nil {
		return err
	}
	if recorded {
		return ErrRecorded
	}
	return ErrPending
}

// FinishUsage records the usage of a committed or adopted turn. Call it in the
// transaction that settles the turn, with the usage of the result or of the
// checkpoint. Nil means that the provider reported none. Repeating it with the
// same numbers does nothing. The model and reasoning must be those that the turn
// began with.
func FinishUsage(tx *store.Tx, op Operation, u *provider.Usage) error {
	if u == nil {
		u = &provider.Usage{}
	}
	for _, n := range []*int64{u.InputTokens, u.CachedInputTokens, u.CacheWriteTokens, u.OutputTokens} {
		if n != nil && *n < 0 {
			return problem.Invalid.Errorf("negative usage")
		}
	}
	r, err := tx.Exec(`UPDATE usage SET completed_at=?, input_tokens=?, cached_input_tokens=?, cache_write_tokens=?, output_tokens=?
WHERE account=? AND session=? AND run=? AND model=? AND reasoning=? AND completed_at IS NULL`,
		time.Now().UnixMilli(), u.InputTokens, u.CachedInputTokens, u.CacheWriteTokens, u.OutputTokens,
		op.Choice.Account, op.Session, op.Run, op.Choice.Model, op.Choice.Reasoning)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 1 {
		return err
	}
	var same bool
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM usage WHERE account=? AND session=? AND run=? AND model=? AND reasoning=? AND completed_at IS NOT NULL
AND input_tokens IS ? AND cached_input_tokens IS ? AND cache_write_tokens IS ? AND output_tokens IS ?)`,
		op.Choice.Account, op.Session, op.Run, op.Choice.Model, op.Choice.Reasoning,
		u.InputTokens, u.CachedInputTokens, u.CacheWriteTokens, u.OutputTokens).Scan(&same)
	if err == nil && !same {
		err = errUsage
	}
	return err
}

// DiscardUsage forgets a turn that never ran or was rolled back. Call it in the
// transaction that releases its inputs. A recorded turn stays.
func DiscardUsage(tx *store.Tx, op Operation) error { return discard(tx, op.key(), op.Run) }

func discard(tx *store.Tx, k key, run id.Run) error {
	_, err := tx.Exec(`DELETE FROM usage WHERE account=? AND session=? AND run=? AND completed_at IS NULL`, k.account, k.session, run)
	return err
}

// settleUsage compares a turn without a result with the checkpoint of its session.
// While the turn is interrupted, it stays pending: only recovery can tell.
func settleUsage(tx *store.Tx, k key, model string, s provider.SessionStatus) error {
	var run id.Run
	err := tx.QueryRow(`SELECT run FROM usage WHERE account=? AND session=? AND completed_at IS NULL`, k.account, k.session).Scan(&run)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	case s.LastCommitted != nil && s.LastCommitted.RunID == string(run):
		c := Choice{Account: k.account, Model: model, Reasoning: s.LastCommitted.Settings.Reasoning}
		return FinishUsage(tx, Operation{Choice: c, Session: k.session, Run: run}, s.LastCommitted.Usage)
	case s.State == provider.SessionIdle:
		return discard(tx, k, run)
	}
	return nil
}

// checkOwner refuses a session that works for somebody else.
func checkOwner(tx *store.Tx, k key, o Owner, model string) error {
	var have Owner
	var used string
	err := tx.QueryRow(`SELECT project, member, agent, model FROM sessions WHERE account=? AND session=?`, k.account, k.session).
		Scan(&have.Project, &have.Member, &have.Agent, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err == nil && (have != o || used != model) {
		err = errOwner
	}
	return err
}

// Totals adds up what the providers reported. Nil means that nothing was
// measured. Missing counts the finished turns without that number.
type Totals struct {
	Runs, Pending                                                  int64
	InputTokens, CachedInputTokens, CacheWriteTokens, OutputTokens *int64
	Missing                                                        struct{ Input, Cached, Writes, Output int64 }
}

func (t *Totals) columns() []any {
	return []any{&t.Runs, &t.Pending, &t.InputTokens, &t.CachedInputTokens, &t.CacheWriteTokens, &t.OutputTokens,
		&t.Missing.Input, &t.Missing.Cached, &t.Missing.Writes, &t.Missing.Output}
}

const totals = ` count(completed_at), count(*)-count(completed_at),
 sum(input_tokens), sum(cached_input_tokens), sum(cache_write_tokens), sum(output_tokens),
 count(completed_at)-count(input_tokens), count(completed_at)-count(cached_input_tokens),
 count(completed_at)-count(cache_write_tokens), count(completed_at)-count(output_tokens) FROM usage `

// AccountUsage covers all members that have used the account.
func AccountUsage(tx *store.Tx, account id.Account) (t Totals, err error) {
	err = tx.QueryRow(`SELECT`+totals+`WHERE account=?`, account).Scan(t.columns()...)
	return t, err
}

// SessionUsage covers one conversation.
func SessionUsage(tx *store.Tx, account id.Account, session string) (t Totals, err error) {
	err = tx.QueryRow(`SELECT`+totals+`WHERE account=? AND session=?`, account, session).Scan(t.columns()...)
	return t, err
}

// Share is the part of a member's usage that one agent had with one model.
type Share struct {
	Account  id.Account
	Agent    id.Agent
	Provider string
	Model    string
	Totals
}

// MemberUsage covers a member with all its agents, also those that are gone and
// on accounts it can no longer use.
func MemberUsage(tx *store.Tx, member id.Member) (all Totals, shares []Share, err error) {
	if err = tx.QueryRow(`SELECT`+totals+`WHERE member=?`, member).Scan(all.columns()...); err != nil {
		return all, nil, err
	}
	rows, err := tx.Query(`SELECT account, agent, provider, model,`+totals+`WHERE member=?
GROUP BY account, agent, provider, model ORDER BY account, agent, provider, model`, member)
	if err != nil {
		return all, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s Share
		if err := rows.Scan(append([]any{&s.Account, &s.Agent, &s.Provider, &s.Model}, s.columns()...)...); err != nil {
			return all, nil, err
		}
		shares = append(shares, s)
	}
	return all, shares, rows.Err()
}
