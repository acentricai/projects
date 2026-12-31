package loop

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

const reminder = "You ended your turn without sending the human a message since %s reached you. They can't see your final response. If you owe them a reply, send it now with `send_message`. Otherwise just end your turn."

// remind gives an agent one more turn if a person has written to it and it has not
// sent them a message since. Some models put the answer into their final response,
// which nobody sees. Call it with each commit. It looks at the messages of the last
// turns, because one may have waited for work that is still underway.
//
// What counts is when the model got the message, not when it was sent: a reply that was
// already on its way answers something else. If the message was also in turns before that
// were rolled back, a reply in one of those counts.
//
// There is one reminder at most for each message. It names the oldest one that is due,
// and covers those that the model got after that. An older one still waits for its work.
func (s *Service) remind(tx *store.Tx, who team.Subject) error {
	if s.ToldHuman == nil {
		return nil
	}
	if who.Role == team.Subagent {
		// It may end without a report. Then its parent has no other turn.
		parent, err := team.Find(tx, who.Parent)
		if err != nil {
			return err
		}
		var busy bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM turns WHERE agent=? AND state IN ('active', 'uncertain'))`, parent.Agent).Scan(&busy); err != nil || busy {
			return err
		}
		who = parent
	}
	if who.Archived {
		return nil
	}
	told, err := s.ToldHuman(tx, who)
	if err != nil {
		return err
	}
	type message struct {
		key, ref string
		seen     int64
	}
	var open []message
	rows, err := tx.Query(`WITH recent AS (SELECT run FROM turns WHERE agent=?1 ORDER BY number DESC LIMIT 100),
 seen AS MATERIALIZED (SELECT json_extract(o.value, '$.key') AS key, min(e.at) AS at FROM recent JOIN transcript e ON e.run=recent.run AND e.head IS NOT NULL JOIN json_each(e.origins) o GROUP BY 1)
 SELECT i.key, json_extract(i.body, '$.ref'), seen.at FROM recent JOIN inputs i ON i.run=recent.run JOIN seen ON seen.key=i.key
 WHERE json_extract(i.body, '$.kind')='message' AND json_extract(i.body, '$.from')='human' AND json_extract(i.body, '$.delivery')='direct' AND seen.at>?2
 AND NOT EXISTS (SELECT 1 FROM seen first JOIN inputs r ON r.agent=?1 AND r.key='reminder:' || first.key WHERE first.key=seen.key OR first.at<=seen.at AND r.at>=seen.at)
 ORDER BY seen.at, i.arrival`, who.Agent, told.UnixMilli())
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var m message
		if err := rows.Scan(&m.key, &m.ref, &m.seen); err != nil {
			return err
		}
		open = append(open, m)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil || len(open) == 0 {
		return err
	}
	since, err := s.underway(tx, who)
	if err != nil {
		return err
	}
	for _, m := range open {
		if m.seen > since {
			// A notice does not continue an agent that was paused meanwhile.
			return s.Enqueue(tx, who.Agent, Input{Key: "reminder:" + m.key, Kind: KindSystem, Delivery: team.Notice, Text: fmt.Sprintf(reminder, m.ref)})
		}
	}
	return nil
}

// underway is when the latest work began that still brings the agent another turn: a
// background command, or what it last wrote to a subagent that is busy. The end of a
// turn is too early to remind it of a message that is older than that. Work from before
// the message does not count, because a development server can run for days. Nor does a
// subagent that only a person or a direct message can continue.
func (s *Service) underway(tx *store.Tx, who team.Subject) (since int64, err error) {
	started, err := s.Background(tx, who.Agent)
	if err != nil {
		return 0, err
	}
	since = started.UnixMilli()
	var helpers []id.Agent
	if who.Role == team.Member {
		children, err := team.Children(tx, who, "", false)
		if err != nil {
			return 0, err
		}
		for _, c := range children {
			helpers = append(helpers, c.Agent)
		}
	}
	for _, a := range helpers {
		var at int64
		var busy bool
		err := tx.QueryRow(`SELECT coalesce((SELECT max(at) FROM inputs WHERE agent=?1 AND json_extract(body, '$.from')='parent'), 0),
 EXISTS(SELECT 1 FROM turns WHERE agent=?1 AND state IN ('active', 'uncertain')) OR EXISTS(SELECT 1 FROM inputs WHERE agent=?1 AND run IS NULL)
 WHERE NOT EXISTS (SELECT 1 FROM loops WHERE agent=?1 AND (paused OR problem<>''))
 AND NOT EXISTS (SELECT 1 FROM waits WHERE agent=?1 AND due<0)`, a).Scan(&at, &busy)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err == nil && !busy {
			started, err = s.Background(tx, a)
			busy = !started.IsZero()
		}
		if err != nil {
			return 0, err
		}
		if busy {
			since = max(since, at)
		}
	}
	// A result that has arrived comes with the next turn.
	list, err := json.Marshal(helpers)
	if err != nil {
		return 0, err
	}
	var arrived bool
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM inputs WHERE agent=? AND run IS NULL
 AND (json_extract(body, '$.kind')='bash' OR json_extract(body, '$.from') IN (SELECT value FROM json_each(?))))`, who.Agent, string(list)).Scan(&arrived)
	if arrived {
		since = math.MaxInt64
	}
	return since, err
}
