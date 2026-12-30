package devices

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"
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

// Enter checks the token of a request. Call Leave when the request has ended.
func (d *Devices) Enter(ctx context.Context, token string) (*Session, error) {
	return d.enter(ctx, true, `token=?`, digest(token))
}

// EnterDevice is for a request that was let in otherwise, on behalf of a device. It
// does not count as a use of the device.
func (d *Devices) EnterDevice(ctx context.Context, id string) (*Session, error) {
	return d.enter(ctx, false, `id=?`, id)
}

func (d *Devices) enter(ctx context.Context, use bool, which string, arg any) (*Session, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	s := &Session{devices: d}
	v := &s.Device
	err := d.db.QueryRow(`SELECT id, name, created, last_used FROM devices WHERE `+which+` AND last_used>?`, arg, idleSince(now)).
		Scan(&v.ID, &v.Name, &v.Created, &v.LastUsed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSignedOut
	}
	if err != nil {
		return nil, err
	}
	if use && v.LastUsed <= now.Add(-touchEvery).UnixMilli() {
		v.LastUsed = now.UnixMilli()
		if _, err := d.db.Exec(`UPDATE devices SET last_used=? WHERE id=?`, v.LastUsed, v.ID); err != nil {
			return nil, err
		}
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
	var free int
	if err := d.db.QueryRow(`PRAGMA freelist_count`).Scan(&free); err == nil && free > 0 {
		_, _ = d.db.Exec(`PRAGMA incremental_vacuum(64)`)
	}
	var last sql.NullInt64
	if err := d.db.QueryRow(`SELECT min(last_used) FROM devices`).Scan(&last); err != nil || !last.Valid {
		return cleanEvery, err
	}
	due := time.UnixMilli(last.Int64).Add(IdleLimit).Sub(now)
	return max(time.Millisecond, min(due, cleanEvery)), nil
}

func (d *Devices) dropRemoved(ctx context.Context, drop func(context.Context, string) error) error {
	d.mu.Lock()
	removed, err := ids(d.db.Query(`SELECT id FROM removed_devices`))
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
			_, err = d.db.Exec(`DELETE FROM removed_devices WHERE id=?`, id)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
