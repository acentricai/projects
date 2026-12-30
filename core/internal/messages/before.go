package messages

import (
	"slices"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
)

// Before returns the newest messages shared with the owner before a number,
// oldest first. Zero means the end of the conversation.
func Before(tx *store.Tx, member id.Member, before int64, limit int) ([]Message, error) {
	rows, err := tx.Query(columns+`WHERE member=? AND (?=0 OR number<?) AND (sender='human' OR recipient='human') ORDER BY number DESC LIMIT ?`, member, before, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		m, _, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	slices.Reverse(out)
	return out, rows.Err()
}
