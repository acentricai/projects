package loop

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

const reminder = "You ended your turn without sending the human a message since %s reached you. They can't see your final response. If you owe them a reply, send it now with `send_message`. Otherwise just end your turn."

// remind gives an agent one more turn if a person has written to it and it ended its
// turn without a message to them. Some models put the answer into their final response,
// which nobody sees. Call it with the commit. A message is part of only one committed
// turn, so there is one reminder at most, and one covers all messages of the turn.
//
// What counts is when the model got the message, not when it was sent: a reply that was
// already on its way answers something else. If the message was also in turns before that
// were rolled back, a reply in one of those counts.
func (s *Service) remind(tx *store.Tx, t turn) error {
	if s.ToldHuman == nil || t.Role == team.Subagent {
		return nil
	}
	told, err := s.ToldHuman(tx, t.Subject)
	if err != nil {
		return err
	}
	var key, ref string
	err = tx.QueryRow(`WITH now AS (SELECT number FROM turns WHERE run=?1),
 seen AS (SELECT json_extract(o.value, '$.key') AS key, min(e.at) AS at FROM turns t JOIN transcript e ON e.run=t.run AND e.head IS NOT NULL JOIN json_each(e.origins) o
  WHERE t.agent=?2 AND t.number<=(SELECT number FROM now)
  AND t.number>coalesce((SELECT max(number) FROM turns WHERE agent=?2 AND number<(SELECT number FROM now) AND state<>'rolled_back'), 0) GROUP BY 1)
 SELECT i.key, json_extract(i.body, '$.ref') FROM inputs i JOIN seen ON seen.key=i.key
 WHERE i.run=?1 AND json_extract(i.body, '$.kind')='message' AND json_extract(i.body, '$.from')='human' AND json_extract(i.body, '$.delivery')='direct' AND seen.at>?3
 ORDER BY i.arrival LIMIT 1`, t.run, t.Agent, told.UnixMilli()).Scan(&key, &ref)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// A notice does not continue an agent that was paused meanwhile.
	return s.Enqueue(tx, t.Agent, Input{Key: "reminder:" + key, Kind: KindSystem, Delivery: team.Notice, Text: fmt.Sprintf(reminder, ref)})
}
