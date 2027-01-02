package devices

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/acentricai/projects/core/internal/store"
)

const (
	touchEvery = time.Minute // Not every request needs a write.
	cleanEvery = time.Hour   // At the latest, in case the clock was changed.
	firstRetry = time.Second
	lastRetry  = time.Minute
	dropLimit  = 10 * time.Second
)

// Session is one running request of a paired browser.
type Session struct {
	Device Device
	// Ends with the request, and with ErrSignedOut as its cause when the device is
	// removed. Everything done for the request must use it.
	Context context.Context
	cancel  context.CancelCauseFunc
	devices *Devices
}

const (
	queryByToken = `SELECT id, name, created, last_used FROM devices WHERE token=? AND last_used>?`
	queryByID    = `SELECT id, name, created, last_used FROM devices WHERE id=? AND last_used>?`
)

// Enter checks the token of a request. Call Leave when the request has ended.
func (d *Devices) Enter(ctx context.Context, token string) (*Session, error) {
	return d.enter(ctx, true, queryByToken, digest(token))
}

// EnterDevice is for a request that was let in otherwise, on behalf of a device. It
// does not count as a use of the device.
func (d *Devices) EnterDevice(ctx context.Context, id string) (*Session, error) {
	return d.enter(ctx, false, queryByID, id)
}

func (d *Devices) enter(ctx context.Context, use bool, query string, arg any) (*Session, error) {
	now := time.Now()
	s, err := d.admit(ctx, query, arg, now)
	if err != nil || !use || s.Device.LastUsed > now.Add(-touchEvery).UnixMilli() {
		return s, err
	}
	s.Device.LastUsed = now.UnixMilli()
	// Without the lock, because this can wait for other writes of Core. Requests that
	// come at the same moment all write, but only the first changes something.
	err = d.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE devices SET last_used=? WHERE id=? AND last_used<?`, s.Device.LastUsed, s.Device.ID, s.Device.LastUsed)
		return err
	})
	if err != nil {
		s.Leave()
		return nil, err
	}
	return s, nil
}

// admit finds the device and counts the request as running, in one step.
func (d *Devices) admit(ctx context.Context, query string, arg any, now time.Time) (*Session, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := &Session{devices: d}
	v := &s.Device
	err := d.db.Read(context.WithoutCancel(ctx), func(tx *store.Tx) error {
		return tx.QueryRow(query, arg, idleSince(now)).Scan(&v.ID, &v.Name, &v.Created, &v.LastUsed)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSignedOut
	}
	if err != nil {
		return nil, err
	}
	s.Context, s.cancel = context.WithCancelCause(ctx)
	if d.running[v.ID] == nil {
		d.running[v.ID] = map[*Session]struct{}{}
	}
	d.running[v.ID][s] = struct{}{}
	return s, nil
}

func (s *Session) Leave() {
	d := s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	if delete(d.running[s.Device.ID], s); len(d.running[s.Device.ID]) == 0 {
		delete(d.running, s.Device.ID)
	}
	if errors.Is(context.Cause(s.Context), ErrSignedOut) {
		d.wakeRun() // It waits for the last request of a removed device.
	}
	s.cancel(nil)
}

func (d *Devices) wakeRun() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Run removes devices that were not used for too long. For every removed device
// it calls drop until that returns nil, also after a restart. It returns when ctx
// ends.
func (d *Devices) Run(ctx context.Context, drop func(ctx context.Context, device string) error) {
	retry := firstRetry
	for {
		wait, err := d.removeIdle()
		if err = errors.Join(err, d.dropRemoved(ctx, drop)); err == nil {
			retry = firstRetry
		} else if ctx.Err() == nil {
			slog.Warn("cleaning up after removed devices failed and will be repeated", "error", err, "after", retry)
			wait, retry = min(wait, retry), min(2*retry, lastRetry)
		}
		select {
		case <-ctx.Done():
			return
		case <-d.wake:
		case <-time.After(wait):
		}
	}
}

// removeIdle returns when to call it again: when the next device is due, so that
// what it has open ends on time.
func (d *Devices) removeIdle() (time.Duration, error) {
	now := time.Now()
	if err := d.remove(idle, idleSince(now)); err != nil {
		return cleanEvery, err
	}
	var last sql.NullInt64
	err := d.db.Read(context.Background(), func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT min(last_used) FROM devices`).Scan(&last)
	})
	if err != nil || !last.Valid {
		return cleanEvery, err
	}
	due := time.UnixMilli(last.Int64).Add(IdleLimit).Sub(now)
	return max(time.Millisecond, min(due, cleanEvery)), nil
}

func (d *Devices) dropRemoved(ctx context.Context, drop func(context.Context, string) error) error {
	d.mu.Lock()
	removed, err := d.removed()
	// A request that still runs could leave something pending after the drop.
	var ready []string
	for _, id := range removed {
		if len(d.running[id]) == 0 {
			ready = append(ready, id)
		}
	}
	d.mu.Unlock()
	errs := []error{err}
	for _, id := range ready {
		limited, cancel := context.WithTimeout(ctx, dropLimit)
		err := drop(limited, id)
		cancel()
		if err == nil {
			err = d.write(func(tx *store.Tx) error {
				_, err := tx.Exec(`DELETE FROM removed_devices WHERE id=?`, id)
				return err
			})
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (d *Devices) removed() (list []string, err error) {
	err = d.db.Read(context.Background(), func(tx *store.Tx) error {
		list, err = ids(tx.Query(`SELECT id FROM removed_devices`))
		return err
	})
	return list, err
}
