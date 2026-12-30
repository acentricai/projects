package messages

import (
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// A page has at most this many messages, and fewer if they are long. It always has
// one, because a single message can be longer than the budget.
const (
	pageSize  = 50
	pageBytes = 2 << 20

	maxPreview = 240
)

const withHuman = ` AND (sender='human' OR recipient='human') `

// After returns the first messages between the owner and a member after a number,
// oldest first, and whether there are later ones.
func After(tx *store.Tx, member id.Member, number int64) ([]Message, bool, error) {
	return page(tx, false, pageSize, `WHERE member=? AND number>?`+withHuman+`ORDER BY number LIMIT ?`, member, number, pageSize+1)
}

// Before returns the last messages between the owner and a member before a number,
// oldest first, and whether there are earlier ones. Zero is the end of the
// conversation.
func Before(tx *store.Tx, member id.Member, number int64) ([]Message, bool, error) {
	list, more, err := page(tx, false, pageSize, `WHERE member=? AND (?=0 OR number<?)`+withHuman+`ORDER BY number DESC LIMIT ?`, member, number, number, pageSize+1)
	slices.Reverse(list)
	return list, more, err
}

// page reads up to limit messages. A query that asks for one more also learns
// whether there are more. As previews, they have only the beginning of their text.
func page(tx *store.Tx, previews bool, limit int, where string, args ...any) (list []Message, more bool, err error) {
	rows, err := tx.Query(columns+where, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	size := 0
	for rows.Next() {
		m, _, err := scan(rows)
		if err != nil {
			return nil, false, err
		}
		if previews {
			m.Content = excerpt(m.Content, maxPreview)
		}
		size += len(m.Content)
		if more = len(list) == limit || len(list) > 0 && size > pageBytes; more {
			break
		}
		list = append(list, m)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, false, err
	}
	return list, more, attachments(tx, list)
}

// Unread returns the number of the newest message to the owner if the owner has
// not seen it yet, or zero.
func Unread(tx *store.Tx, member id.Member) (number int64, err error) {
	err = tx.QueryRow(`SELECT number FROM messages WHERE member=? AND recipient='human'
 AND number>coalesce((SELECT number FROM reads WHERE member=messages.member), 0) ORDER BY number DESC LIMIT 1`, member).Scan(&number)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return number, err
}

// LastAt returns the time of the newest message in the conversations of a member,
// or zero. That includes the ones the owner does not see.
func LastAt(tx *store.Tx, member id.Member) (time.Time, error) {
	var at int64
	err := tx.QueryRow(`SELECT at FROM messages WHERE member=? ORDER BY number DESC LIMIT 1`, member).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	return time.UnixMilli(at).UTC(), err
}

// MarkRead says that the owner has seen the messages up to one from the member.
// It never goes back, because another device may be further ahead.
func (s *Service) MarkRead(tx *store.Tx, member id.Member, number int64) error {
	var ok bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM messages WHERE member=? AND number=? AND recipient='human')`, member, number).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return problem.Invalid.Errorf("%d is not the number of a message from this member", number)
	}
	r, err := tx.Exec(`INSERT INTO reads(member, number) VALUES(?, ?)
 ON CONFLICT(member) DO UPDATE SET number=excluded.number WHERE excluded.number>reads.number`, member, number)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 0 {
		return err
	}
	return s.log.Touch(tx, events.Member, string(member))
}
