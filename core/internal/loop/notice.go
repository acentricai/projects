package loop

import (
	"fmt"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// TellManager gives the Manager a notice about a member, because the owner sees only the
// members that they work with. The text goes on after the name.
//
// A Manager that is stopped itself hears nothing, or notices would pile up that are
// old when it reads them.
func (s *Service) TellManager(tx *store.Tx, who team.Subject, text string) error {
	return s.tellManager(tx, who, text, "member:")
}

// tellStop says that a member has stopped. Call it once for each stop, and not for each
// attempt. W is the limit that stopped it, or nil. The Manager hears nothing of its own
// limit, which ends for both.
func (s *Service) tellStop(tx *store.Tx, who team.Subject, text string, w *wait) error {
	if paused, err := isPaused(tx, who.Agent); err != nil || paused {
		return err // Somebody has stopped it already.
	}
	key := "stopped:"
	if w != nil {
		key = "limit:" + string(w.account) + ":"
		manager, err := team.Primary(tx, who.Project, "")
		if err != nil {
			return err
		}
		used, _, err := team.AgentChoice(tx, manager.Agent)
		if err != nil {
			return err
		}
		if used.Account == w.account {
			// With another model it may still work. If it does not, this is the only notice
			// that waits for it, also after its turn is rolled back.
			waiting := used.Model == w.model
			if !waiting {
				err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM inputs WHERE agent=?1 AND key BETWEEN ?2 AND ?2 || '~'
 AND (run IS NULL OR run IN (SELECT run FROM turns WHERE agent=?1 AND state IN ('active', 'uncertain'))))`, manager.Agent, key).Scan(&waiting)
			}
			if err != nil || waiting {
				return err
			}
		}
	}
	return s.tellManager(tx, who, text, key)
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
	var stopped bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM loops WHERE agent=?1 AND (paused OR problem<>''))
 OR EXISTS(SELECT 1 FROM waits WHERE agent=?1 AND reason='limit' AND due<>0)`, manager.Agent).Scan(&stopped); err != nil || stopped {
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
