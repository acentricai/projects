package events

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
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

// Event is one entry of the project journal.
type Event struct {
	Number  int64 // Assigned by Record.
	Project id.Project
	Member  id.Member
	Type    Type
	At      time.Time       // Assigned by Record.
	Data    json.RawMessage // A JSON object. Empty means no data.
	// Private feedback guards, never sent to tools or scripts.
	Sender     id.Agent
	Automation bool
}

// MarshalJSON exposes only the public event. Position, not the clock, orders it.
func (e Event) MarshalJSON() ([]byte, error) {
	if string(e.Data) == "{}" {
		e.Data = nil
	}
	return json.Marshal(struct {
		ID     string          `json:"id"`
		Type   Type            `json:"type"`
		Time   time.Time       `json:"time"`
		Member id.Member       `json:"member"`
		Data   json.RawMessage `json:"data,omitempty"`
	}{Ref(e.Number), e.Type, e.At.UTC().Truncate(time.Second), e.Member, e.Data})
}

var ErrInvalid = problem.Invalid.Errorf("invalid event filter")

func Ref(position int64) string { return "e" + strconv.FormatInt(position, 10) }

func Position(id string) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimPrefix(id, "e"), 10, 64)
	if err != nil || n < 0 || Ref(n) != id {
		return 0, ErrInvalid
	}
	return n, nil
}

type Definition struct {
	Type        Type     `json:"type"`
	Description string   `json:"description"`
	Fields      []string `json:"fields"`
}

var catalog = func() []Definition {
	var result []Definition
	add := func(name Type, description string, fields ...string) {
		result = append(result, Definition{name, description, append([]string{}, fields...)})
	}
	add(MemberCreated, "A human or the manager created a member.", "name", "creator")
	add(MemberArchived, "The member was archived.")
	add(MemberUnarchived, "The member was reopened.")
	add(MemberDeleted, "A member was deleted.", "name")
	add(MemberWorking, "The first loop or Bash command started in this member.")
	add(MemberIdle, "All loops and Bash commands stopped, including subagents. Work may be unfinished.")
	add(MemberFailed, "The primary agent encountered a blocking runtime failure.", "reason")
	add(MemberLimitReached, "A provider limit blocked the primary agent. resets_at is optional.", "account", "model", "reason", "resets_at")
	add(MachineUnavailable, "The Machine became unavailable. Normal sleep is excluded.", "reason")
	add(MachineRecovered, "The Machine recovered from an outage.")
	add(MessageSent, "An explicit message between a human, manager or member was stored.", "id", "from", "to")
	return result
}()

func Types() []Definition {
	out := slices.Clone(catalog)
	for i := range out {
		out[i].Fields = slices.Clone(out[i].Fields)
	}
	return out
}

func ValidType(kind Type) bool {
	return slices.ContainsFunc(catalog, func(d Definition) bool { return d.Type == kind })
}

// Record adds an event in the transaction of the change it reports. Reject
// undeclared data rather than leaking it into the public journal.
func (l *Log) Record(tx *store.Tx, e Event) error {
	i := slices.IndexFunc(catalog, func(d Definition) bool { return d.Type == e.Type })
	if e.Project == "" || e.Member == "" || i < 0 {
		return fmt.Errorf("invalid event %q", e.Type)
	}
	if len(e.Data) == 0 {
		e.Data = json.RawMessage("{}")
	} else {
		var data map[string]string
		if err := json.Unmarshal(e.Data, &data); err != nil || data == nil {
			return fmt.Errorf("invalid data for %s", e.Type)
		}
		for k := range data {
			if !slices.Contains(catalog[i].Fields, k) {
				return fmt.Errorf("unexpected field for %s", e.Type)
			}
		}
	}
	_, err := tx.Exec(`INSERT INTO journal(project,member,type,at,data,sender,automation) VALUES(?,?,?,?,?,?,?)`,
		e.Project, e.Member, e.Type, time.Now().UnixMilli(), string(e.Data), e.Sender, e.Automation)
	if err != nil {
		return err
	}
	// A deleted member contributes no further activity. Retain its history,
	// without inventing an idle or recovery edge during deletion.
	if e.Type == MemberDeleted {
		if _, err := tx.Exec(`DELETE FROM work WHERE project=? AND member=?`, e.Project, e.Member); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM outages WHERE project=? AND member=?`, e.Project, e.Member); err != nil {
			return err
		}
	}
	tx.AfterCommit(l.wakeJournal)
	return nil
}

// LimitReached records a new provider limit wait of the primary agent.
// The producer verifies that the wait has a nonzero due time.
func (l *Log) LimitReached(tx *store.Tx, project id.Project, member id.Member, account id.Account, model, reason string, resetsAt time.Time) error {
	data := map[string]string{"account": string(account), "model": model, "reason": reason}
	if resetsAt.After(time.Unix(0, 0)) {
		data["resets_at"] = resetsAt.UTC().Truncate(time.Second).Format(time.RFC3339)
	}
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return l.Record(tx, Event{Project: project, Member: member, Type: MemberLimitReached, Data: b})
}

// DropProject removes its history in the transaction that removes a project.
// Removing a member, in contrast, must preserve the history.
func (l *Log) DropProject(tx *store.Tx, project id.Project) error {
	for _, q := range []string{`DELETE FROM journal WHERE project=?`, `DELETE FROM work WHERE project=?`, `DELETE FROM outages WHERE project=?`} {
		if _, err := tx.Exec(q, project); err != nil {
			return err
		}
	}
	return nil
}
