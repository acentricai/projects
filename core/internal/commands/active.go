package commands

import (
	"encoding/json"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
)

// Activity carries only the information needed to correlate an active command
// with its transcript entry. Key is the digest of the tool call, not the Host
// command ID. Never expose either to clients.
type Activity struct {
	Agent      id.Agent
	Key        string
	Background bool
	StartedAt  time.Time
}

// Active is a local snapshot of unfinished Bash calls in submission order.
func Active(tx *store.Tx, agents []id.Agent) ([]Activity, error) {
	encoded, err := json.Marshal(agents)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(`SELECT agent,key,delivery NOT IN ('','inline'),submitted FROM commands
 WHERE finished=0 AND kind='bash' AND agent IN (SELECT value FROM json_each(?)) ORDER BY submitted,rowid`, string(encoded))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Activity
	for rows.Next() {
		var a Activity
		var ms int64
		if err := rows.Scan(&a.Agent, &a.Key, &a.Background, &ms); err != nil {
			return nil, err
		}
		a.StartedAt = time.UnixMilli(ms).UTC()
		out = append(out, a)
	}
	return out, rows.Err()
}

// Background returns when the latest background command of an agent began that has not
// delivered its result yet, or zero.
func Background(tx *store.Tx, a id.Agent) (time.Time, error) {
	var ms int64
	err := tx.QueryRow(`SELECT coalesce(max(submitted), 0) FROM commands
 WHERE agent=? AND kind='bash' AND delivery NOT IN ('','inline') AND acked=0`, a).Scan(&ms)
	if err != nil || ms == 0 {
		return time.Time{}, err
	}
	return time.UnixMilli(ms).UTC(), nil
}
