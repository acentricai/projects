package messages

import (
	"encoding/json"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// Wake saves an automation's private notice, not an explicit message.sent.
// The firing already deduplicates the request. The sender and the input's
// structured trigger survive removal of the definition and its receipts.
func (s *Service) Wake(tx *store.Tx, to team.Subject, automation id.Automation, name, key, text string, trigger json.RawMessage) (Message, error) {
	if to.Archived || to.Role != team.Member && to.Role != team.Manager {
		return Message{}, problem.Conflict.Errorf("automation owner unavailable")
	}
	var source loop.Trigger
	if err := json.Unmarshal(trigger, &source); err != nil {
		return Message{}, err
	}
	m := Message{ID: id.New[id.Message](), Project: to.Project, Member: to.Member, From: string(automation), To: to.Address(), Delivery: team.Notice, Content: text, At: time.Now().UTC().Truncate(time.Millisecond)}
	err := tx.QueryRow(`INSERT INTO messages(id,project,member,sender,recipient,delivery,content,at,key,digest)
 VALUES(?,?,?,?,?,?,?,?,?,x'') RETURNING number`, m.ID, m.Project, m.Member, m.From, m.To, m.Delivery, m.Content, m.At.UnixMilli(), key).Scan(&m.Number)
	if err != nil {
		return Message{}, err
	}
	in := loop.Input{Key: string(m.ID), Kind: loop.KindMessage, Delivery: m.Delivery, Ref: m.Ref(), From: m.From, Name: name, Text: m.Content, Trigger: &source, At: m.At}
	if err = s.loop.Enqueue(tx, to.Agent, in); err != nil {
		return Message{}, err
	}
	return m, s.log.Touch(tx, events.Member, string(m.Member))
}
