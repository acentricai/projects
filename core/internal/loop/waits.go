package loop

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

const (
	failureDelay = 2 * time.Second  // After the first failure.
	limitDelay   = 30 * time.Second // After the first refusal that does not say when to come back.
	maxDelay     = 15 * time.Minute

	// If nobody can say whether a limit is over, a turn finds out after this many
	// waits, which is about half an hour. If it is refused, it costs nothing.
	limitTries = 6

	// A refused login can be revoked, or its server is down for a moment. Core tries
	// again this often before somebody has to sign in: after about two minutes.
	loginTries = 6

	// An account can be in use for a moment, for example while its runtime is replaced.
	// That is no failure, so this delay stays the same and no attempt counts.
	busyDelay = 2 * time.Second

	checkTime   = 20 * time.Second // To ask whether a limit is over.
	explainTime = 10 * time.Second // To ask whether a limit explains a failure.
)

// Reason is why an agent waits before its next turn.
type Reason string

const (
	Failure  Reason = "failure"  // Something failed that may work soon.
	Limit    Reason = "limit"    // The account has reached a limit.
	Ready    Reason = "ready"    // The limit was of another choice. A resume or a direct input continues the agent.
	Recovery Reason = "recovery" // The last turn is being looked at.
)

// wait keeps an agent from starting turns. A limit is only checked once it is due,
// and any wait after that is due later. So an answer that belongs to an earlier wait
// is found out by comparing the two.
type wait struct {
	reason   Reason
	due      int64 // When to try again, or for a limit, to ask if it is over. -1 is Ready, and 0 only counts attempts.
	attempts int
	login    bool // The provider did not take the login. Then attempts counts only that.

	// Of a limit.
	account id.Account
	model   string
	kind    provider.LimitReason
	window  string // The provider's name for what is used up, if it said so.
	reset   int64  // When that renews, or 0 if nobody knows.
}

// readWait returns the zero wait if there is none.
func readWait(tx *store.Tx, a id.Agent) (w wait, err error) {
	err = tx.QueryRow(`SELECT reason, due, attempts, login, account, model, kind, window, reset FROM waits WHERE agent=?`, a).
		Scan(&w.reason, &w.due, &w.attempts, &w.login, &w.account, &w.model, &w.kind, &w.window, &w.reset)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return w, err
}

func backoff(first time.Duration, attempts int) time.Duration {
	return min(first<<min(attempts, 10), maxDelay)
}

// hold keeps an agent from starting turns, after a failure or at a limit. Without a
// known time the wait gets longer with each attempt. It does nothing if the next
// turn uses another choice, because this says nothing about that one.
func (s *Service) hold(tx *store.Tx, who team.Subject, saved accounts.Choice, failure error) error {
	limit, _ := errors.AsType[*provider.LimitError](failure)
	if now, _, err := team.AgentChoice(tx, who.Agent); err != nil || now != saved {
		return err
	}
	last, err := readWait(tx, who.Agent)
	if err != nil {
		return err
	}
	now := time.Now()
	w, first := wait{reason: Failure, login: errors.Is(failure, provider.ErrLoginRefused)}, failureDelay
	if limit != nil {
		w, first = wait{reason: Limit, account: saved.Account, model: saved.Model, kind: limit.Kind, window: limit.WindowID}, limitDelay
		if limit.ResetsAt.After(now) {
			w.reset = limit.ResetsAt.UnixMilli()
		}
	}
	if last.reason == w.reason && last.login == w.login {
		w.attempts = last.attempts
	}
	// The same refusal as before the last try is no news.
	repeated := w.reason == Limit && w.reset == 0 && last.reason == Limit && last.account == w.account && last.model == w.model && last.kind == w.kind && last.window == w.window
	if w.due = w.reset; w.due == 0 {
		w.due = now.Add(backoff(first, w.attempts)).UnixMilli()
	}
	_, err = tx.Exec(`INSERT OR REPLACE INTO waits(agent, reason, due, attempts, login, account, model, kind, window, reset) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		who.Agent, w.reason, w.due, w.attempts+1, w.login, w.account, w.model, w.kind, w.window, w.reset)
	if err != nil {
		return err
	}
	if limit != nil && !repeated && who.Role != team.Subagent {
		if err := s.log.LimitReached(tx, who.Project, who.Member, w.account, w.model, string(w.kind), moment(w.reset)); err != nil {
			return err
		}
	}
	if w.news(last) {
		if err := s.tellManager(tx, who, w.limitText(), &w); err != nil {
			return err
		}
	}
	return s.touch(tx, who.Project, who.Member)
}

func moment(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// check asks whether a limit is over, once its wait is due. It only opens the gate
// for the next turn, or closes it for longer. The answer counts only for the wait
// and the choice that it was asked for.
func (s *Service) check(ctx context.Context, a id.Agent, slot *slot) error {
	var w wait
	var choice accounts.Choice
	var grants accounts.Grants
	var revision int64
	err := s.db.Read(ctx, func(tx *store.Tx) (err error) {
		if w, err = readWait(tx, a); err != nil {
			return err
		}
		choice, grants, revision, err = team.Assignment(tx, a)
		return err
	})
	if err != nil || w.reason != Limit || w.due <= 0 {
		return err
	}
	next := w
	next.due = 0
	if w.account == choice.Account && w.model == choice.Model {
		limits, err := s.ask(ctx, a, w, grants, slot)
		switch {
		case ctx.Err() != nil:
			return nil
		case err == nil:
			next = w.after(limits, time.Now())
		case errors.Is(err, accounts.ErrBusy):
			next.due = time.Now().Add(busyDelay).UnixMilli()
		case !permanent(err):
			next = w.unknown(time.Now())
		} // Otherwise the next turn meets the same problem, and reports it.
	}
	return s.save(ctx, func(tx *store.Tx) error {
		if now, err := readWait(tx, a); err != nil || now != w {
			return err
		}
		if _, now, err := team.AgentChoice(tx, a); err != nil || now != revision {
			return err
		}
		who, err := team.Find(tx, a)
		if err != nil {
			return err
		}
		if paused, err := isPaused(tx, a); err != nil || paused {
			return err
		}
		if _, err := tx.Exec(`UPDATE waits SET due=?, reset=?, attempts=? WHERE agent=?`, next.due, next.reset, next.attempts, a); err != nil {
			return err
		}
		return s.touch(tx, who.Project, who.Member)
	})
}

// ask reads the limits. If the wait ends meanwhile, for example because somebody
// resumes the agent, it gives up, so that the turn does not wait for the answer.
func (s *Service) ask(ctx context.Context, a id.Agent, w wait, grants accounts.Grants, slot *slot) (accounts.Limits, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTime)
	defer cancel()
	type answer struct {
		limits accounts.Limits
		err    error
	}
	answers := make(chan answer, 1)
	go func() {
		limits, err := s.accounts.PreviewLimits(ctx, w.account, grants, w.model)
		answers <- answer{limits, err}
	}()
	for {
		select {
		case x := <-answers:
			return x.limits, x.err
		case <-slot.wake:
			var now wait
			if err := s.db.Read(ctx, func(tx *store.Tx) (err error) { now, err = readWait(tx, a); return err }); err != nil || now != w {
				cancel()
			}
		}
	}
}

// again is the same limit, looked at again after a delay.
func (w wait) again(now time.Time) wait {
	w.due = now.Add(backoff(limitDelay, w.attempts)).UnixMilli()
	w.attempts++
	return w
}

// unknown is a limit that the provider says nothing useful about. That does not mean
// that it is over, so the agent asks again, but not forever: once the known time has
// passed, or after some tries without one, the next turn finds out. If that is
// refused, there is one turn for each further check.
func (w wait) unknown(now time.Time) wait {
	if w.reset > 0 && !moment(w.reset).After(now) || w.attempts >= limitTries {
		w.due, w.attempts = 0, max(w.attempts, limitTries)
		return w
	}
	return w.again(now)
}

// until is the same limit with a new time.
func (w wait) until(reset, now time.Time) wait {
	if !reset.After(now) {
		return w.again(now)
	}
	w.due, w.reset = reset.UnixMilli(), reset.UnixMilli()
	w.attempts++
	return w
}

// after is what the current limits of the account mean for a wait that is due. Only
// what was refused counts: another window or model says nothing about this one.
func (w wait) after(l accounts.Limits, now time.Time) wait {
	if l.Account != w.account || l.CheckedAt.IsZero() {
		return w.unknown(now)
	}
	if l.CheckedAt.Before(moment(w.reset)) {
		return w.again(now) // The next answer is newer.
	}
	unknown := l.Unavailable != "" && w.kind != provider.RateLimit
	for _, x := range l.Windows {
		switch {
		case w.window != "" && x.ID != w.window || len(x.Models) > 0 && !slices.Contains(x.Models, w.model):
		case x.NeedsRefresh:
			unknown = true // These numbers are from before it renewed.
		case x.Exhausted:
			return w.until(x.ResetsAt, now)
		}
	}
	if w.kind == provider.SpendLimitReached {
		for _, p := range l.Pools {
			if p.SpendControlReached == nil || !*p.SpendControlReached || w.window != "" && w.window != p.ID {
				continue
			}
			if p.IndividualLimit == nil {
				return w.again(now)
			}
			return w.until(p.IndividualLimit.ResetsAt, now)
		}
	}
	if l.OrdinaryUsageAllowed != nil && !*l.OrdinaryUsageAllowed && (l.ExtraUsageEnabled == nil || !*l.ExtraUsageEnabled) {
		return w.again(now)
	}
	if unknown {
		return w.unknown(now)
	}
	// Nothing measurable is in the way. A rate limit, for example, has no window. The
	// next turn finds out.
	w.due = 0
	return w
}

// explain adds the limit behind a failed turn if the provider does not name it
// itself. Antigravity only shows its limits separately. A fresh one that is used up
// for this model counts, never the text of an error.
func (s *Service) explain(ctx context.Context, a admission, failure error) error {
	if _, limited := errors.AsType[*provider.LimitError](failure); failure == nil || limited || permanent(failure) || errors.Is(failure, provider.ErrLoginRefused) || errors.Is(failure, context.Canceled) {
		return failure
	}
	ctx, cancel := context.WithTimeout(ctx, explainTime)
	defer cancel()
	var account accounts.Account
	if err := s.db.Read(ctx, func(tx *store.Tx) (err error) { account, err = accounts.Get(tx, a.choice.Account); return err }); err != nil || account.Provider != "antigravity" {
		return failure
	}
	l, err := s.accounts.PreviewLimits(ctx, a.choice.Account, a.grants, a.choice.Model)
	if err != nil {
		return failure
	}
	for _, x := range l.Windows {
		if slices.Contains(x.Models, a.choice.Model) && x.Exhausted && !x.NeedsRefresh {
			return errors.Join(failure, &provider.LimitError{Kind: provider.UsageLimit, WindowID: x.ID, ResetsAt: x.ResetsAt})
		}
	}
	return failure
}

// ChoiceChanged ends what stopped these agents because of their old account, model
// or effort. At a limit they become Ready: a new choice alone does not spend
// anything. A running turn keeps its choice. Call it in the transaction that saves
// the new one.
func (s *Service) ChoiceChanged(tx *store.Tx, agents []id.Agent) error {
	list, err := json.Marshal(agents)
	if err != nil {
		return err
	}
	for _, query := range []string{
		`DELETE FROM waits WHERE (reason='failure' OR due=0) AND agent IN (SELECT value FROM json_each(?))`,
		`UPDATE waits SET due=-1 WHERE agent IN (SELECT value FROM json_each(?))`,
		`UPDATE loops SET problem='' WHERE agent IN (SELECT value FROM json_each(?))
 AND problem IN ('selection_denied', 'authentication_required', 'model_unavailable', 'provider_unavailable', 'archive_unavailable', 'handoff_unsupported')`,
	} {
		if _, err := tx.Exec(query, string(list)); err != nil {
			return err
		}
	}
	tx.AfterCommit(s.signal)
	return nil
}
