package loop

import (
	"fmt"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// TellManager gives the Manager a notice about a member that does not go on by itself,
// because the owner sees only the members that they work with. The text goes on after the
// name. While the Manager is stopped, the notice waits. Call it once for each failure.
func (s *Service) TellManager(tx *store.Tx, who team.Subject, text string) error {
	return s.tellManager(tx, who, text, "member:")
}

// tellStop says that a member has stopped with a problem. Call it once for each stop, and
// not for each attempt. Somebody can continue the member in vain before the Manager reads
// the notice. That is no second one. A notice in a turn of the Manager counts as read:
// then the Manager may have continued the member, and has to hear that it did not help.
func (s *Service) tellStop(tx *store.Tx, who team.Subject, p Problem) error {
	if paused, err := isPaused(tx, who.Agent); err != nil || paused {
		return err // Somebody has stopped it already.
	}
	manager, err := team.Primary(tx, who.Project, "")
	if err != nil {
		return err
	}
	key := "stopped:" + string(who.Agent) + ":" + string(p) + ":"
	var waiting bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM inputs WHERE agent=?1 AND key BETWEEN ?2 AND ?2 || '~' AND run IS NULL)`, manager.Agent, key).Scan(&waiting); err != nil || waiting {
		return err
	}
	return s.tellManager(tx, who, "has stopped with "+string(p)+" and waits for somebody to act.", key)
}

// tellLimit says that a member is at a limit. It goes on by itself, so nothing waits for
// a Manager that is stopped too: the notices would pile up, and be old when it reads
// them. It also hears nothing of its own limit, which ends for both.
func (s *Service) tellLimit(tx *store.Tx, who team.Subject, w wait) error {
	if paused, err := isPaused(tx, who.Agent); err != nil || paused {
		return err
	}
	manager, err := team.Primary(tx, who.Project, "")
	if err != nil {
		return err
	}
	used, _, err := team.AgentChoice(tx, manager.Agent)
	if err != nil {
		return err
	}
	same := used.Account == w.account
	if same && used.Model == w.model {
		return nil
	}
	// With another model of the same account it may still work. If it does not, this is the
	// only notice that waits for it, also after its turn is rolled back.
	key := "limit:" + string(w.account) + ":"
	var silent bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM loops WHERE agent=?1 AND (paused OR problem<>''))
 OR EXISTS(SELECT 1 FROM waits WHERE agent=?1 AND reason='limit' AND due<>0)
 OR ?3 AND EXISTS(SELECT 1 FROM inputs WHERE agent=?1 AND key BETWEEN ?2 AND ?2 || '~'
 AND (run IS NULL OR run IN (SELECT run FROM turns WHERE agent=?1 AND state IN ('active', 'uncertain'))))`, manager.Agent, key, same).Scan(&silent); err != nil || silent {
		return err
	}
	return s.tellManager(tx, who, w.limitText(), key)
}

func (s *Service) tellManager(tx *store.Tx, who team.Subject, text, key string) error {
	// Who may be from before a turn, and the member was archived meanwhile.
	who, err := team.Find(tx, who.Agent)
	if err != nil || who.Role != team.Member || who.Archived {
		return err
	}
	manager, err := team.Primary(tx, who.Project, "")
	if err != nil || manager.Archived {
		return err
	}
	return s.Enqueue(tx, manager.Agent, Input{
		Key: key + string(id.New[id.Input]()), Kind: KindSystem, Delivery: team.Notice,
		Text: fmt.Sprintf("Member %s (%s) %s See tools member get %s.", who.Name, who.Member, text, who.Member),
	})
}

// limitText says it without the names that providers give their limits.
func (w wait) limitText() string {
	if w.reset == 0 {
		return "has reached a limit of its account. Core checks by itself when it can continue."
	}
	return "has reached a limit of its account. It continues by itself after " + moment(w.reset).Format(time.DateTime) + " UTC."
}

// news says whether this wait stops an agent that was not stopped by the last one. A
// rate limit is over in a moment, like a failure.
func (w wait) news(last wait) bool {
	stops := func(w wait) bool { return w.reason == Limit && w.kind != provider.RateLimit }
	return stops(w) && !stops(last)
}
