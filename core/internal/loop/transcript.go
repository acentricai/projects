package loop

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
)

// Entry is an event with the turn it belongs to. Positions grow across all agents
// and have gaps. The sequence of the event counts within its turn.
type Entry struct {
	Position int64
	At       time.Time
	Session  string
	Provider string
	Choice   accounts.Choice
	Outcome  string // The state of the turn: active, uncertain, committed, adopted or rolled_back.
	Final    uint64 // The sequence of its last message, once it is known.
	Event    provider.Event
	Origins  []Origin // Of a message made of inputs.
	// After this event the provider summarized the conversation.
	Compaction bool
}

// Window selects entries after one position and up to another. Through zero reads
// to the end. An empty kind reads all.
type Window struct {
	After, Through int64
	Kind           provider.EventKind
}

// Transcript returns up to limit entries of an agent, oldest first, including those
// of turns that were rolled back.
func (s *Service) Transcript(tx *store.Tx, a id.Agent, w Window, limit int) ([]Entry, error) {
	return entries(tx, a, w, false, limit)
}

// entries leaves out what the conversation does not remember if settled is set.
func entries(tx *store.Tx, a id.Agent, w Window, settled bool, limit int) ([]Entry, error) {
	rows, err := tx.Query(`SELECT e.position, e.at, t.session, t.provider, t.account, t.model, t.reasoning, t.persistent, t.state, coalesce(t.final, 0), e.event, coalesce(e.origins, '[]'),
 t.state IN ('committed', 'adopted') AND EXISTS(SELECT 1 FROM boundaries b WHERE b.position=e.position)
 FROM transcript e JOIN turns t ON t.run=e.run WHERE e.agent=?1 AND e.position>?2 AND (?3=0 OR e.position<=?3)
 AND (?4='' OR json_extract(e.event, '$.kind')=?4) AND (NOT ?5 OR t.state IN ('committed', 'adopted')) ORDER BY e.position LIMIT ?6`, a, w.After, w.Through, w.Kind, settled, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		var e Entry
		var at int64
		var event, origins string
		if err := rows.Scan(&e.Position, &at, &e.Session, &e.Provider, &e.Choice.Account, &e.Choice.Model, &e.Choice.Reasoning, &e.Choice.Persistent, &e.Outcome, &e.Final, &event, &origins, &e.Compaction); err != nil {
			return nil, err
		}
		e.At = time.UnixMilli(at).UTC()
		err := errors.Join(json.Unmarshal([]byte(event), &e.Event), json.Unmarshal([]byte(origins), &e.Origins))
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
