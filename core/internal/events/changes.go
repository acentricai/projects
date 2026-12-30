package events

import (
	"embed"
	"errors"
	"sync"

	"github.com/acentricai/projects/core/internal/store"
)

//go:embed schema
var files embed.FS

var Schema = store.Schema{Module: "events", Files: files}

// Log writes both records and wakes their readers.
type Log struct {
	mu    sync.Mutex
	next  chan struct{}
	hints hints
}

func New() *Log {
	return &Log{next: make(chan struct{}), hints: hints{listeners: map[*Hints]struct{}{}, recent: map[Change]bool{}}}
}

// Next returns a channel that closes after the next commit with something new.
// Get it before reading, so that nothing falls in between.
func (l *Log) Next() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.next
}

func (l *Log) wake() {
	l.mu.Lock()
	defer l.mu.Unlock()
	close(l.next)
	l.next = make(chan struct{})
}

// Kind is the kind of an object that screens show. core/api lists the same ones.
type Kind string

const (
	Account Kind = "account"
	GitHub  Kind = "github" // There is one, with the ID "settings".
	Machine Kind = "machine"
	Member  Kind = "member"
	Owner   Kind = "owner" // There is one, with the ID "owner".
	Project Kind = "project"
)

// Change says that an object is new, different or gone.
type Change struct {
	Number int64
	Kind   Kind
	ID     string
}

// Touch marks an object as changed in the transaction that changes it.
func (l *Log) Touch(tx *store.Tx, kind Kind, id string) error {
	if kind == "" || id == "" {
		return errors.New("a change needs a kind and an ID")
	}
	_, err := tx.Exec(`INSERT INTO changes(kind, id, number) VALUES(?, ?, (SELECT coalesce(max(number), 0) + 1 FROM changes))
ON CONFLICT(kind, id) DO UPDATE SET number=excluded.number`, kind, id)
	if err != nil {
		return err
	}
	tx.AfterCommit(l.wake)
	return nil
}

// Head returns the number of the latest change.
func (l *Log) Head(tx *store.Tx) (n int64, err error) {
	err = tx.QueryRow(`SELECT coalesce(max(number), 0) FROM changes`).Scan(&n)
	return n, err
}

// Changes returns up to limit changes after a number, oldest first.
func (l *Log) Changes(tx *store.Tx, after int64, limit int) ([]Change, error) {
	rows, err := tx.Query(`SELECT number, kind, id FROM changes WHERE number>? ORDER BY number LIMIT ?`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Change
	for rows.Next() {
		var c Change
		if err := rows.Scan(&c.Number, &c.Kind, &c.ID); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
