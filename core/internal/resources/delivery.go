package resources

import (
	"context"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/store"
)

// WakeDelivery is a hint after a committed grant change. Rows, not
// notifications on this channel, survive Core crashes.
func (s *Service) WakeDelivery() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// ServeRevocations runs once per Core. One slow server must not block
// other resources. A failed delivery is retried with the same event ID.
func (s *Service) ServeRevocations(ctx context.Context) {
	const parallel = 8
	active := map[string]bool{}
	finished := make(chan string, parallel)
	var wg sync.WaitGroup
	defer wg.Wait()
	for ctx.Err() == nil {
		delay := time.Minute
		if len(active) < parallel {
			pending, err := s.pending(ctx, parallel)
			if err != nil {
				delay = time.Second
			}
			for _, p := range pending {
				if active[p.id] {
					continue
				}
				if until := time.Until(time.UnixMilli(p.due)); until > 0 {
					delay = min(delay, until)
					break
				}
				active[p.id] = true
				wg.Go(func() {
					s.deliver(ctx, p.id, p.attempts)
					finished <- p.id
				})
				if len(active) == parallel {
					break
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case id := <-finished:
			delete(active, id)
		case <-time.After(delay):
		}
	}
}

type pendingNotice struct {
	id       string
	attempts int
	due      int64
}

func (s *Service) pending(ctx context.Context, limit int) (out []pendingNotice, err error) {
	err = s.db.Read(ctx, func(tx *store.Tx) error {
		rows, err := tx.Query(`SELECT id,attempts,due FROM revocations ORDER BY due,rowid LIMIT ?`, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p pendingNotice
			if err := rows.Scan(&p.id, &p.attempts, &p.due); err != nil {
				return err
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	return
}

// A retry uses current credentials. A move deletes pending notices. Recheck
// the notice and revision after TLS, before writing the authorization header.
func (s *Service) sendNotice(ctx context.Context, key string) error {
	var msg revocation
	var endpoint Endpoint
	var auth requestAuth
	var rev int64
	err := s.db.Read(ctx, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT n.id,n.resource,r.project,n.member,n.grant_id,r.endpoint,r.revision,r.bearer,r.managed_by='human' FROM revocations n JOIN resources r ON n.resource=r.id WHERE n.id=?`, key).Scan(&msg.ID, &msg.ResourceID, &msg.ProjectID, &msg.MemberID, &msg.GrantID, &endpoint.URL, &rev, &auth.token, &auth.ownerEndpoint)
	})
	if err != nil {
		return err
	}
	confirm := func(ctx context.Context) error {
		return s.db.Read(ctx, func(tx *store.Tx) error {
			var ok bool
			err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM revocations n JOIN resources r ON n.resource=r.id WHERE n.id=? AND r.revision=?)`, key, rev).Scan(&ok)
			if err == nil && !ok {
				return ErrMissing
			}
			return err
		})
	}
	return s.request(ctx, endpoint, auth, "revoke", msg, nil, confirm)
}

func (s *Service) deliver(ctx context.Context, key string, attempts int) {
	sent := s.sendNotice(ctx, key) == nil
	if ctx.Err() != nil {
		return
	}
	err := s.db.Write(ctx, func(tx *store.Tx) error {
		if sent {
			_, err := tx.Exec(`DELETE FROM revocations WHERE id=?`, key)
			return err
		}
		delay := min(time.Minute, time.Second<<min(attempts, 6))
		_, err := tx.Exec(`UPDATE revocations SET attempts=attempts+1,due=? WHERE id=?`, time.Now().Add(delay).UnixMilli(), key)
		return err
	})
	if err != nil {
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}
