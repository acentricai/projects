package automations

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func (s *Service) schedule(ctx context.Context) {
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for ctx.Err() == nil {
		if err := s.poll(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("Could not process all automation triggers. Retrying.")
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

type candidate struct {
	project id.Project
	key     id.Automation
}

// Idle polls take no write lock. Cache only the visible journal heads for
// this snapshot; an edit, archive or deletion can win before process runs.
func (s *Service) poll(ctx context.Context) error {
	var work []candidate
	err := s.db.Read(ctx, func(tx *store.Tx) error {
		rows, err := tx.Query(`SELECT d.project,d.id,d.member,x.cursor FROM automations d JOIN triggers x ON x.automation=d.id
 WHERE d.enabled AND (x.next_at<=? OR x.cursor IS NOT NULL)`, now().UnixMilli())
		if err != nil {
			return err
		}
		defer rows.Close()
		heads := map[id.Member]int64{}
		for rows.Next() {
			var c candidate
			var member id.Member
			var cursor *int64
			if err := rows.Scan(&c.project, &c.key, &member, &cursor); err != nil {
				return err
			}
			head, ok := heads[member]
			if !ok {
				owner, err := team.Primary(tx, c.project, member)
				if err != nil {
					return err
				}
				if owner.Archived {
					heads[member] = -1
					continue
				}
				if cursor != nil {
					scope := events.Scope{Project: c.project}
					if owner.Role != team.Manager {
						scope.Member = member
					}
					page, err := s.log.Page(tx, scope, events.Filter{Live: true})
					if err != nil {
						return err
					}
					head = page.Cursor
					heads[member] = head
				}
			}
			if head >= 0 && (cursor == nil || *cursor < head) {
				work = append(work, c)
			}
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	var first error
	for _, c := range work {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := s.db.Write(ctx, func(tx *store.Tx) error { return s.process(tx, c) })
		if err != nil && !errors.Is(err, ErrMissing) && first == nil {
			first = err
		}
	}
	return first
}

// Automatic producers have no live caller; check project readiness and read
// the current owner and definition inside their admission transaction.
func (s *Service) source(tx *store.Tx, c candidate) (Definition, error) {
	mgr, err := team.Primary(tx, c.project, "")
	if err != nil {
		return Definition{}, missing(err)
	}
	if err = s.available(tx, mgr); err != nil {
		return Definition{}, err
	}
	return (Access{s: s, tx: tx, project: c.project}).Get(c.key)
}

func (s *Service) process(tx *store.Tx, c candidate) error {
	d, err := s.source(tx, c)
	if err != nil || !d.Enabled || d.Archived {
		return err
	}
	at := now()
	if len(d.When.Events) > 0 {
		return s.consume(tx, d, at)
	}
	if d.NextAt.IsZero() || d.NextAt.After(at) {
		return nil
	}
	next, err := d.When.advance(d.NextAt, at)
	if err != nil {
		return err
	}
	kind := "timer"
	if d.When.Cron != "" {
		kind = "cron"
	} else if d.When.EveryMS > 0 {
		kind = "interval"
	}
	data, err := json.Marshal(struct {
		ScheduledAt time.Time `json:"scheduled_at"`
		Timezone    string    `json:"timezone,omitempty"`
	}{d.NextAt, d.When.Timezone})
	if err != nil {
		return err
	}
	f := newFiring(d, kind, "system", data, at)
	key := strconv.FormatInt(d.Revision, 10) + ":" + d.NextAt.Format(time.RFC3339Nano)
	if err = s.admit(tx, d, &f, key); err != nil {
		return err
	}
	fault.Point("automations/timer/admitted")
	_, err = tx.Exec(`UPDATE triggers SET next_at=? WHERE automation=?`, deadline(next), d.ID)
	return err
}

// Page materializes the batch before admission. A rollback restores both
// the cursor and the receipts, including the wakes they would have created.
func (s *Service) consume(tx *store.Tx, d Definition, at time.Time) error {
	page, err := s.log.Page(tx, d.scope(), events.Filter{Types: d.When.Events, Member: d.When.MemberID, After: d.cursor, Limit: 32})
	if err != nil {
		return err
	}
	for _, e := range page.Events {
		if feedback(d, e) {
			continue
		}
		data, err := json.Marshal(e)
		if err != nil {
			return err
		}
		f := newFiring(d, "event", "system", data, at)
		if err = s.admit(tx, d, &f, events.Ref(e.Number)); err != nil {
			return err
		}
	}
	fault.Point("automations/events/admitted")
	_, err = tx.Exec(`UPDATE triggers SET cursor=? WHERE automation=?`, page.Cursor, d.ID)
	return err
}

// Suppress direct feedback. A script that causes business events must
// still guard against any chains of its own making.
func feedback(d Definition, e events.Event) bool {
	switch e.Type {
	case events.MemberWorking, events.MemberIdle:
		return e.Member == d.MemberID && (d.Kind == "wake" || e.Automation)
	case events.MessageSent:
		return e.Sender == d.owner.Agent
	}
	return false
}
