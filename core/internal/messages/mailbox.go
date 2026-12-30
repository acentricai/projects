package messages

import (
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// What an agent can read: the messages that it has sent or received itself.
const mine = `WHERE project=? AND (sender=? OR recipient=?) `

// Get returns a message with its whole text.
func Get(tx *store.Tx, who team.Subject, ref string) (Message, error) {
	none := problem.NotFound.Errorf("there is no message %s", ref)
	number, ok := Number(ref)
	if !ok {
		return Message{}, none
	}
	m, _, err := scan(tx.QueryRow(columns+mine+`AND number=?`, who.Project, who.Address(), who.Address(), number))
	if errors.Is(err, sql.ErrNoRows) {
		err = none
	}
	if err != nil {
		return Message{}, err
	}
	list := []Message{m}
	err = attachments(tx, list)
	return list[0], err
}

// Filter selects messages. An address is what the agent uses to write to somebody,
// or the ID of an automation. Empty selects all.
type Filter struct {
	With, From, To string // With is the other side.
	After          int64
	Limit          int
	Newest         bool // Those at the end, and not those next to After.
	Full           bool // Otherwise the content is only the beginning.
}

// List returns the messages of an agent that match, oldest first. It returns fewer
// than Limit if they are long.
func List(tx *store.Tx, who team.Subject, f Filter) ([]Message, error) {
	where, args := mine+`AND number>? `, []any{who.Project, who.Address(), who.Address(), f.After}
	for _, c := range []struct{ clause, value string }{
		{`AND iif(recipient=?2, sender, recipient)=? `, f.With}, // ?2 is who.
		{`AND sender=? `, f.From},
		{`AND recipient=? `, f.To},
	} {
		if c.value == "" {
			continue
		}
		address, err := addressOf(tx, who, c.value)
		if err != nil {
			return nil, err
		}
		where, args = where+c.clause, append(args, address)
	}
	order := `ORDER BY number LIMIT ?`
	if f.Newest {
		order = `ORDER BY number DESC LIMIT ?`
	}
	list, _, err := page(tx, !f.Full, f.Limit, where+order, append(args, f.Limit)...)
	if f.Newest {
		slices.Reverse(list)
	}
	return list, err
}

// addressOf is what messages have stored for an address that who uses. IDs are
// taken as they are, because their owner may be gone.
func addressOf(tx *store.Tx, who team.Subject, value string) (string, error) {
	switch value {
	case string(team.Human), string(team.Manager):
		return value, nil
	case "self":
		return who.Address(), nil
	}
	for _, prefix := range []string{id.Member("").Prefix(), id.Agent("").Prefix(), id.Automation("").Prefix()} {
		if strings.HasPrefix(value, prefix) {
			return value, nil
		}
	}
	to, err := team.Route(tx, who, value)
	return to.Address(), err
}

// ReplyRef names the message that this one answers, or is empty.
func (m Message) ReplyRef() string { return ref(m.ReplyTo) }
