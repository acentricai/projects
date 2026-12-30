package store

import (
	"bytes"
	"database/sql"
	"errors"
	"time"

	"github.com/acentricai/projects/core/internal/problem"
)

var (
	ErrConflict = problem.Conflict.Errorf("this request key was already used for a different request")
	errNoKey    = problem.Invalid.Errorf("a request key of 1 to 200 characters is required")
)

// Request identifies a request that must have its effect only once.
type Request struct {
	Scope     string // What the key is unique in, such as a project. May be empty.
	Actor     string // Who asks.
	Operation string
	Key       string   // Chosen by the caller, who repeats it when unsure about the answer.
	Digest    [32]byte // Of the original request, before anything is looked up or filled in.
}

// Replay looks for an earlier request with the same key. Call it first in the
// transaction. If found, return the result and do nothing else. A different
// request under the same key returns ErrConflict.
func Replay(tx *Tx, r Request) (result string, found bool, err error) {
	if r.Key == "" || len(r.Key) > 200 {
		return "", false, errNoKey
	}
	var digest []byte
	err = tx.QueryRow(`SELECT digest, result FROM receipts WHERE scope=? AND actor=? AND operation=? AND key=?`,
		r.Scope, r.Actor, r.Operation, r.Key).Scan(&digest, &result)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, err
	case !bytes.Equal(digest, r.Digest[:]):
		return "", false, ErrConflict
	}
	return result, true, nil
}

// Result returns what an earlier request led to, for a reader that knows its key
// but not its content. To repeat a request, use Replay.
func Result(tx *Tx, scope, actor, operation, key string) (result string, found bool, err error) {
	err = tx.QueryRow(`SELECT result FROM receipts WHERE scope=? AND actor=? AND operation=? AND key=?`, scope, actor, operation, key).Scan(&result)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return result, err == nil, err
}

// Save stores the result in the transaction that has the effect.
func Save(tx *Tx, r Request, result string) error {
	if r.Key == "" || len(r.Key) > 200 {
		return errNoKey
	}
	_, err := tx.Exec(`INSERT INTO receipts(scope, actor, operation, key, digest, result, at) VALUES(?, ?, ?, ?, ?, ?, ?)`,
		r.Scope, r.Actor, r.Operation, r.Key, r.Digest[:], result, time.Now().UnixMilli())
	return err
}
