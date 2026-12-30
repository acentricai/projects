package events

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
)

// Type is one of the events that agents and automations can see.
type Type string

const (
	MemberCreated      Type = "member.created"
	MemberArchived     Type = "member.archived"
	MemberUnarchived   Type = "member.unarchived"
	MemberDeleted      Type = "member.deleted"
	MemberWorking      Type = "member.working"
	MemberIdle         Type = "member.idle"
	MemberFailed       Type = "member.failed"
	MemberLimitReached Type = "member.limit_reached"
	MachineUnavailable Type = "machine.unavailable"
	MachineRecovered   Type = "machine.recovered"
	MessageSent        Type = "message.sent"
)

var types = []Type{
	MemberCreated, MemberArchived, MemberUnarchived, MemberDeleted, MemberWorking, MemberIdle,
	MemberFailed, MemberLimitReached, MachineUnavailable, MachineRecovered, MessageSent,
}

// Event is one entry of the project journal.
type Event struct {
	Number  int64 // Assigned by Record.
	Project id.Project
	Member  id.Member
	Type    Type
	At      time.Time       // Assigned by Record.
	Data    json.RawMessage // A JSON object. Empty means no data.
}

// Record adds an event in the transaction of the change it reports.
func (l *Log) Record(tx *store.Tx, e Event) error {
	if e.Project == "" || e.Member == "" || !slices.Contains(types, e.Type) {
		return fmt.Errorf("invalid event %q", e.Type)
	}
	if len(e.Data) == 0 {
		e.Data = json.RawMessage("{}")
	}
	_, err := tx.Exec(`INSERT INTO journal(project, member, type, at, data) VALUES(?, ?, ?, ?, ?)`,
		e.Project, e.Member, e.Type, time.Now().UnixMilli(), string(e.Data))
	if err != nil {
		return err
	}
	tx.AfterCommit(l.wake)
	return nil
}

// Journal returns up to limit events of a project after a number, oldest first.
func (l *Log) Journal(tx *store.Tx, project id.Project, after int64, limit int) ([]Event, error) {
	rows, err := tx.Query(`SELECT number, project, member, type, at, data FROM journal WHERE project=? AND number>? ORDER BY number LIMIT ?`, project, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var at int64
		var data string
		if err := rows.Scan(&e.Number, &e.Project, &e.Member, &e.Type, &at, &data); err != nil {
			return nil, err
		}
		e.At, e.Data = time.UnixMilli(at).UTC(), json.RawMessage(data)
		out = append(out, e)
	}
	return out, rows.Err()
}
