package loop

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
)

// Glance is an entry in short, for a view that is read often. It never has a whole
// message, tool call or result.
type Glance struct {
	Position int64
	At       time.Time
	Agent    id.Agent
	Kind     provider.EventKind
	Outcome  string // Of the turn, see Entry.
	Text     string // Up to 240 characters of a message, a command or a result.
	Tool     string
	Failed   bool // The tool call ended with an error.
}

// Recent returns up to limit entries of some agents, oldest first. Without a start
// these are the latest ones, otherwise those that follow the start.
func Recent(tx *store.Tx, agents []id.Agent, start *int64, kind provider.EventKind, limit int) ([]Glance, error) {
	list, err := json.Marshal(agents)
	if err != nil {
		return nil, err
	}
	query := `SELECT e.position, e.at, e.agent, t.state, json_extract(e.event, '$.kind'),
 substr(coalesce(json_extract(e.event, '$.item.text'), json_extract(e.event, '$.item.arguments.command'),
 json_extract(e.event, '$.item.arguments.content'), json_extract(e.event, '$.item.result.text'), ''), 1, 240),
 coalesce(json_extract(e.event, '$.item.name'), ''), coalesce(json_extract(e.event, '$.item.result.isError'), 0)
 FROM transcript e JOIN turns t ON t.run=e.run
 WHERE e.agent IN (SELECT value FROM json_each(?1)) AND e.position>?2 AND (?3='' OR json_extract(e.event, '$.kind')=?3) ORDER BY e.position `
	after := int64(0)
	if start == nil {
		query += `DESC `
	} else {
		after = *start
	}
	rows, err := tx.Query(query+`LIMIT ?4`, string(list), after, kind, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Glance
	for rows.Next() {
		var g Glance
		var at int64
		if err := rows.Scan(&g.Position, &at, &g.Agent, &g.Outcome, &g.Kind, &g.Text, &g.Tool, &g.Failed); err != nil {
			return nil, err
		}
		g.At = time.UnixMilli(at).UTC()
		out = append(out, g)
	}
	if start == nil {
		slices.Reverse(out)
	}
	return out, rows.Err()
}

// LastWorked says when each agent last did something in a turn. An agent that never had
// a turn is left out.
func LastWorked(tx *store.Tx, agents []id.Agent) (map[id.Agent]time.Time, error) {
	return lastAt(tx, agents, `SELECT a.value, coalesce((SELECT at FROM transcript WHERE agent=a.value ORDER BY position DESC LIMIT 1), 0) FROM json_each(?) a`)
}

// LastActive says when each agent last received something or did something in a
// turn. An agent without either is left out.
func LastActive(tx *store.Tx, agents []id.Agent) (map[id.Agent]time.Time, error) {
	// Inputs of finished turns are in the transcript.
	return lastAt(tx, agents, `SELECT a.value, max(
 coalesce((SELECT at FROM transcript WHERE agent=a.value ORDER BY position DESC LIMIT 1), 0),
 coalesce((SELECT at FROM inputs WHERE agent=a.value AND run IS NULL ORDER BY arrival DESC LIMIT 1), 0),
 coalesce((SELECT max(at) FROM inputs WHERE run=(SELECT run FROM turns WHERE agent=a.value AND state IN ('active', 'uncertain'))), 0))
 FROM json_each(?) a`)
}

func lastAt(tx *store.Tx, agents []id.Agent, query string) (map[id.Agent]time.Time, error) {
	list, err := json.Marshal(agents)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(query, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[id.Agent]time.Time{}
	for rows.Next() {
		var a id.Agent
		var at int64
		if err := rows.Scan(&a, &at); err != nil {
			return nil, err
		}
		if at > 0 {
			out[a] = time.UnixMilli(at).UTC()
		}
	}
	return out, rows.Err()
}
