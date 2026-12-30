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

const (
	// Non-matching journal events are skipped without taking the single writer
	// until the cursor lags by this many entries, bounding replay scans.
	cursorAdvanceBatch = 256
	// Coalesce continuous bursts of journal events to at most 5 Hz.
	eventCoalesce = 200 * time.Millisecond
	// Cap sleeps while a timer is pending so suspend or forward clock jumps
	// are noticed promptly without polling when no timer is scheduled.
	maxTimerSleep = 30 * time.Second
)

type pollResult struct {
	nextAt    time.Time
	hasEvents bool
	more      bool
	retry     bool
}

func (s *Service) schedule(ctx context.Context) {
	var lastEventWake time.Time
	for ctx.Err() == nil {
		journal := s.log.NextJournal()
		changes := s.log.Next()
		res, err := s.pollOnce(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Warn("Could not process all automation triggers. Retrying.")
			res.retry = true
		}
		if res.more {
			continue
		}
		wait := time.Duration(-1)
		if !res.nextAt.IsZero() {
			wait = min(max(res.nextAt.Sub(s.now()), 0), maxTimerSleep)
		}
		if res.retry && (wait < 0 || wait > time.Second) {
			wait = time.Second
		}
		var journalC <-chan struct{}
		if res.hasEvents {
			if since := time.Since(lastEventWake); !lastEventWake.IsZero() && since < eventCoalesce {
				coalesce := eventCoalesce - since
				if wait < 0 || coalesce < wait {
					wait = coalesce
				}
			} else {
				journalC = journal
			}
		}
		var changeC <-chan struct{}
		if res.retry {
			changeC = changes
		}
		var timer *time.Timer
		var timerC <-chan time.Time
		if wait >= 0 {
			timer = time.NewTimer(wait)
			timerC = timer.C
		}
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-s.sched:
		case <-journalC:
			lastEventWake = time.Now()
		case <-changeC:
		case <-timerC:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

type candidate struct {
	project id.Project
	key     id.Automation
}

func (s *Service) poll(ctx context.Context) error {
	_, err := s.pollOnce(ctx)
	return err
}

// Idle polls take no write lock. Cache only the visible journal heads for
// this snapshot; an edit, archive or deletion can win before process runs.
func (s *Service) pollOnce(ctx context.Context) (pollResult, error) {
	var res pollResult
	var work []candidate
	nowMS := s.now().UnixMilli()
	err := s.db.Read(ctx, func(tx *store.Tx) error {
		owners := map[id.Member]team.Subject{}
		lookupOwner := func(project id.Project, member id.Member) (team.Subject, error) {
			if o, ok := owners[member]; ok {
				return o, nil
			}
			o, err := team.Primary(tx, project, member)
			if err != nil {
				return team.Subject{}, err
			}
			owners[member] = o
			return o, nil
		}

		rows, err := tx.Query(`SELECT d.project,d.id,d.member,x.spec,x.cursor FROM automations d JOIN triggers x ON x.automation=d.id
 WHERE d.enabled AND (x.next_at<=? OR x.cursor IS NOT NULL)`, nowMS)
		if err != nil {
			return err
		}
		defer rows.Close()
		heads := map[id.Member]int64{}
		for rows.Next() {
			var c candidate
			var member id.Member
			var spec []byte
			var cursor *int64
			if err := rows.Scan(&c.project, &c.key, &member, &spec, &cursor); err != nil {
				return err
			}
			owner, err := lookupOwner(c.project, member)
			if err != nil {
				return err
			}
			if owner.Archived {
				continue
			}
			if cursor == nil {
				work = append(work, c)
				continue
			}
			res.hasEvents = true
			scope := events.Scope{Project: c.project}
			if owner.Role != team.Manager {
				scope.Member = member
			}
			head, ok := heads[member]
			if !ok {
				page, err := s.log.Page(tx, scope, events.Filter{Live: true})
				if err != nil {
					return err
				}
				head = page.Cursor
				heads[member] = head
			}
			if *cursor >= head {
				continue
			}
			var when When
			if err := json.Unmarshal(spec, &when); err != nil {
				return err
			}
			match, err := s.log.Page(tx, scope, events.Filter{Types: when.Events, Member: when.MemberID, After: *cursor, Limit: 1})
			if err != nil {
				return err
			}
			if len(match.Events) > 0 || match.Cursor-*cursor >= cursorAdvanceBatch {
				work = append(work, c)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}

		// Find the earliest upcoming timer deadline using the automation_due index.
		future, err := tx.Query(`SELECT x.next_at,d.project,d.member FROM triggers x JOIN automations d ON d.id=x.automation
 WHERE x.next_at>? AND d.enabled ORDER BY x.next_at ASC`, nowMS)
		if err != nil {
			return err
		}
		defer future.Close()
		for future.Next() {
			var nextMS int64
			var project id.Project
			var member id.Member
			if err := future.Scan(&nextMS, &project, &member); err != nil {
				return err
			}
			owner, err := lookupOwner(project, member)
			if err != nil {
				return err
			}
			if owner.Archived {
				continue
			}
			res.nextAt = time.UnixMilli(nextMS).UTC()
			break
		}
		return future.Err()
	})
	if err != nil {
		return res, err
	}
	var first error
	for _, c := range work {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		var progressed bool
		err := s.db.Write(ctx, func(tx *store.Tx) error {
			var err error
			progressed, err = s.processOne(tx, c)
			return err
		})
		if errors.Is(err, ErrMissing) {
			// Project Manager may still be starting; retry when state changes.
			res.retry = true
			continue
		}
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		if progressed {
			res.more = true
		}
	}
	return res, first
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
	_, err := s.processOne(tx, c)
	return err
}

func (s *Service) processOne(tx *store.Tx, c candidate) (bool, error) {
	d, err := s.source(tx, c)
	if err != nil || !d.Enabled || d.Archived {
		return false, err
	}
	at := s.now()
	if len(d.When.Events) > 0 {
		return s.consume(tx, d, at)
	}
	if d.NextAt.IsZero() || d.NextAt.After(at) {
		return false, nil
	}
	next, err := d.When.advance(d.NextAt, at)
	if err != nil {
		return false, err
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
		return false, err
	}
	f := newFiring(d, kind, "system", data, at)
	key := strconv.FormatInt(d.Revision, 10) + ":" + d.NextAt.Format(time.RFC3339Nano)
	if err = s.admit(tx, d, &f, key); err != nil {
		return false, err
	}
	fault.Point("automations/timer/admitted")
	_, err = tx.Exec(`UPDATE triggers SET next_at=? WHERE automation=?`, deadline(next), d.ID)
	return err == nil, err
}

// Page materializes the batch before admission. A rollback restores both
// the cursor and the receipts, including the wakes they would have created.
func (s *Service) consume(tx *store.Tx, d Definition, at time.Time) (bool, error) {
	page, err := s.log.Page(tx, d.scope(), events.Filter{Types: d.When.Events, Member: d.When.MemberID, After: d.cursor, Limit: 32})
	if err != nil {
		return false, err
	}
	for _, e := range page.Events {
		if feedback(d, e) {
			continue
		}
		data, err := json.Marshal(e)
		if err != nil {
			return false, err
		}
		f := newFiring(d, "event", "system", data, at)
		if err = s.admit(tx, d, &f, events.Ref(e.Number)); err != nil {
			return false, err
		}
	}
	fault.Point("automations/events/admitted")
	_, err = tx.Exec(`UPDATE triggers SET cursor=? WHERE automation=?`, page.Cursor, d.ID)
	return err == nil && len(page.Events) == 32, err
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
