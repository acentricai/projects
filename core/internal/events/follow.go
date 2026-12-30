package events

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// Scope comes from a caller check inside the page transaction, never from
// the filter. Owner and Manager have the whole project; a Member only itself.
type Scope struct {
	Project id.Project
	Member  id.Member
}

type Filter struct {
	Types  []Type
	Member id.Member
	After  int64
	Limit  int
	Live   bool // Snapshot the visible head without returning past events.
	Recent bool // Read the newest matching page in chronological order.
}

type Page struct {
	Events []Event `json:"events"`
	Cursor int64   `json:"cursor"`
}

// Journal returns up to limit events of a project after a number, oldest first.
func (l *Log) Journal(tx *store.Tx, project id.Project, after int64, limit int) ([]Event, error) {
	p, err := l.Page(tx, Scope{Project: project}, Filter{After: after, Limit: limit})
	return p.Events, err
}

// Page materializes one bounded page. An automation can read it, act on the
// matches and advance its cursor in one write transaction. Events those
// actions generate cannot extend the current batch.
func (l *Log) Page(tx *store.Tx, scope Scope, f Filter) (Page, error) {
	if scope.Project == "" {
		return Page{}, problem.Denied.Errorf("no access to this journal")
	}
	if f.Limit == 0 {
		f.Limit = 100
	}
	if f.Limit < 1 || f.Limit > 500 || f.After < 0 ||
		f.Live && f.After != 0 || f.Recent && (f.After != 0 || f.Live) ||
		slices.ContainsFunc(f.Types, func(k Type) bool { return !ValidType(k) }) {
		return Page{}, ErrInvalid
	}
	p := Page{Events: []Event{}, Cursor: f.After}
	where := "project=?"
	args := []any{scope.Project}
	if scope.Member != "" {
		where += " AND member=?"
		args = append(args, scope.Member)
	}
	// Empty filtered reads can skip irrelevant rows, but never reveal the
	// position of another member's last event to a restricted caller.
	if f.Live || len(f.Types) > 0 || f.Member != "" {
		var head int64
		if err := tx.QueryRow(`SELECT coalesce(max(number),0) FROM journal WHERE `+where, args...).Scan(&head); err != nil {
			return Page{}, err
		}
		p.Cursor = max(head, f.After)
		if f.Live || f.After >= head {
			return p, nil
		}
	}
	if f.Member != "" {
		where += " AND member=?"
		args = append(args, f.Member)
	}
	if len(f.Types) > 0 {
		kinds, err := json.Marshal(f.Types)
		if err != nil {
			return Page{}, err
		}
		where += " AND type IN (SELECT value FROM json_each(?))"
		args = append(args, string(kinds))
	}
	order := " ASC"
	if f.Recent {
		order = " DESC"
	}
	rows, err := tx.Query(`SELECT number,member,type,at,data,sender,automation FROM journal WHERE `+where+` AND number>? ORDER BY number`+order+` LIMIT ?`, append(args, f.After, f.Limit)...)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()
	for rows.Next() {
		e := Event{Project: scope.Project}
		var at int64
		var data string
		if err := rows.Scan(&e.Number, &e.Member, &e.Type, &at, &data, &e.Sender, &e.Automation); err != nil {
			return Page{}, err
		}
		e.At, e.Data = time.UnixMilli(at).UTC(), json.RawMessage(data)
		p.Events = append(p.Events, e)
	}
	if err := rows.Err(); err != nil {
		return Page{}, err
	}
	if f.Recent {
		slices.Reverse(p.Events)
	}
	if n := len(p.Events); n > 0 {
		p.Cursor = p.Events[n-1].Number
	}
	return p, nil
}

// Follow is a bounded subscription read. Resolve the caller afresh in every
// snapshot. Capture the wake before reading; it saves latency, not history.
// A consumer resumes from the cursor it actually processed.
func (l *Log) Follow(ctx context.Context, db *store.DB, authorize func(*store.Tx) (Scope, error), f Filter, wait time.Duration) (Page, error) {
	if wait < 0 || wait > 30*time.Second || f.Recent && wait > 0 {
		return Page{}, ErrInvalid
	}
	end := time.Now().Add(wait)
	for {
		next := l.NextJournal()
		var p Page
		err := db.Read(ctx, func(tx *store.Tx) error {
			scope, err := authorize(tx)
			if err != nil {
				return err
			}
			p, err = l.Page(tx, scope, f)
			return err
		})
		if err != nil {
			return Page{}, err
		}
		left := time.Until(end)
		if len(p.Events) > 0 || left <= 0 {
			return p, nil
		}
		f.Live = false
		f.After = p.Cursor
		select {
		case <-ctx.Done():
			return Page{}, ctx.Err()
		case <-next:
		case <-time.After(min(left, 200*time.Millisecond)):
		}
	}
}
