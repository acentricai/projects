package loop

import (
	"encoding/json"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
)

// LastActive says when each agent last received something or did something in a
// turn. An agent without either is left out.
func LastActive(tx *store.Tx, agents []id.Agent) (map[id.Agent]time.Time, error) {
	list, err := json.Marshal(agents)
	if err != nil {
		return nil, err
	}
	// Inputs of finished turns are in the transcript.
	rows, err := tx.Query(`SELECT a.value, max(
 coalesce((SELECT at FROM transcript WHERE agent=a.value ORDER BY position DESC LIMIT 1), 0),
 coalesce((SELECT at FROM inputs WHERE agent=a.value AND run IS NULL ORDER BY arrival DESC LIMIT 1), 0),
 coalesce((SELECT max(at) FROM inputs WHERE run=(SELECT run FROM turns WHERE agent=a.value AND state IN ('active', 'uncertain'))), 0))
 FROM json_each(?) a`, string(list))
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
			out[a] = time.Unix(0, at).UTC()
		}
	}
	return out, rows.Err()
}
