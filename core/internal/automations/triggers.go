package automations

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func deadline(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return at.UnixMilli()
}

// Even if the Manager wrote this rule, it sees only the owner's journal.
func (d Definition) scope() events.Scope {
	scope := events.Scope{Project: d.ProjectID}
	if d.owner.Role != team.Manager {
		scope.Member = d.MemberID
	}
	return scope
}

func (a Access) head(d Definition) (int64, error) {
	p, err := a.s.log.Page(a.tx, d.scope(), events.Filter{Live: true})
	return p.Cursor, err
}

// An equivalent edit leaves the current deadline, cursor, and binding intact.
func (a Access) configure(d *Definition, w When, secret *string, rotate bool, at time.Time) error {
	if rotate && (secret != nil || w.Webhook == "" || d.When.Webhook != w.Webhook) || w.Webhook == "" && secret != nil {
		return ErrInvalid
	}
	var next time.Time
	if !w.equal(d.When) {
		var zone string
		var err error
		if w.Cron != "" && w.Timezone == "" {
			zone, err = team.Timezone(a.tx, d.ProjectID)
			if err != nil {
				return err
			}
		}
		w, next, err = w.resolve(at, zone, d.MemberID)
		if err != nil {
			return err
		}
	}
	if w.equal(d.When) && secret == nil && !rotate {
		return nil
	}
	if d.When.Webhook != w.Webhook {
		d.WebhookPath = ""
	}
	d.When, d.NextAt, d.cursor = w, next, 0
	if w.IsZero() {
		_, err := a.tx.Exec(`DELETE FROM triggers WHERE automation=?`, d.ID)
		return err
	}
	var cursor any
	if len(w.Events) > 0 {
		if w.MemberID != "" {
			if d.owner.Role != team.Manager && w.MemberID != d.MemberID {
				return ErrMissing
			}
			if _, err := team.Primary(a.tx, d.ProjectID, w.MemberID); err != nil {
				return missing(err)
			}
		}
		head, err := a.head(*d)
		if err != nil {
			return err
		}
		d.cursor, cursor = head, head
	}
	var credential []byte
	if w.Webhook != "" {
		if secret == nil {
			d.GeneratedSecret = rand.Text()
			secret = &d.GeneratedSecret
		}
		if len(*secret) < 16 || !printable(*secret, 4096) {
			return ErrInvalid
		}
		if d.WebhookPath == "" {
			d.WebhookPath = WebhookPrefix + strings.ToLower(rand.Text())
		}
		credential = []byte(*secret)
		if w.Webhook == "bearer" {
			sum := sha256.Sum256(credential)
			credential = sum[:]
		}
	}
	spec, err := json.Marshal(w)
	if err != nil {
		return err
	}
	_, err = a.tx.Exec(`INSERT INTO triggers(automation,spec,next_at,cursor,path,credential) VALUES(?,?,?,?,nullif(?,''),?)
 ON CONFLICT(automation) DO UPDATE SET spec=excluded.spec,next_at=excluded.next_at,cursor=excluded.cursor,path=excluded.path,credential=excluded.credential`, d.ID, spec, deadline(next), cursor, d.WebhookPath, credential)
	return err
}

func (a Access) skip(key id.Automation, reason string, at time.Time) error {
	_, err := a.tx.Exec(`UPDATE firings SET status='skipped',action=NULL,reason=?,finished=? WHERE automation=? AND status='pending'`, reason, at.UnixMilli(), key)
	return err
}

// Suspended time isn't downtime. Discard both missed events and deadlines,
// including one-shots, but keep the phase of a recurring interval.
func (a Access) resume(d *Definition, at time.Time) error {
	var err error
	if len(d.When.Events) > 0 {
		d.cursor, err = a.head(*d)
		if err != nil {
			return err
		}
		_, err = a.tx.Exec(`UPDATE triggers SET cursor=? WHERE automation=?`, d.cursor, d.ID)
	} else if !d.NextAt.IsZero() && !d.NextAt.After(at) {
		d.NextAt, err = d.When.advance(d.NextAt, at)
		if err != nil {
			return err
		}
		_, err = a.tx.Exec(`UPDATE triggers SET next_at=? WHERE automation=?`, deadline(d.NextAt), d.ID)
	}
	return err
}

// SetArchived accompanies a change to the member inside the same transaction.
// Closing then reopening must fence pending work even if no worker saw the gap.
func (s *Service) SetArchived(tx *store.Tx, member id.Member, archived bool) error {
	rows, err := tx.Query(`SELECT project,id FROM automations WHERE member=? AND enabled`, member)
	if err != nil {
		return err
	}
	defer rows.Close()
	a := Access{s: s, tx: tx, only: member}
	var keys []id.Automation
	for rows.Next() {
		var key id.Automation
		if err = rows.Scan(&a.project, &key); err != nil {
			return err
		}
		keys = append(keys, key)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	at := a.s.now()
	for _, key := range keys {
		if archived {
			err = a.skip(key, "archived", at)
		} else {
			d, e := a.Get(key)
			if e != nil {
				return e
			}
			err = a.resume(&d, at)
		}
		if err != nil {
			return err
		}
	}
	if len(keys) > 0 {
		tx.AfterCommit(s.wakeSchedule)
	}
	return nil
}
