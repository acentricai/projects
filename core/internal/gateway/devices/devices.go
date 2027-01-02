// Package devices knows which browsers are paired.
//
// Does: pairing keys, sessions, removal. Ends what a removed device still has
// open, and has what was pending for it in Core dropped.
// Owns: the tables devices, pairing_keys and removed_devices.
// Not here: HTTP and cookies.
package devices

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/store"
)

const (
	keyLifetime = 10 * time.Minute
	// IdleLimit is how long a session lasts without being used.
	IdleLimit = 90 * 24 * time.Hour
)

var (
	// ErrSignedOut is also the cause with which the requests of a removed device end.
	ErrSignedOut  = errors.New("this browser is not paired")
	ErrInvalidKey = errors.New("the pairing key is invalid or expired")
	ErrName       = errors.New("a device name has 1 to 100 printable characters")
)

type Device struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Created  int64  `json:"created_at"`
	LastUsed int64  `json:"last_used_at"`
}

// Key pairs one browser. Only its digest is stored.
type Key struct {
	ID      string `json:"id"`
	Key     string `json:"key"`
	Expires int64  `json:"expires_at"`
}

// Devices is safe for concurrent use. It must be the only user of its tables,
// because it also knows which requests are running.
type Devices struct {
	db *store.DB

	// Held while the tables change and while a request enters. So a request either
	// finds its device removed, or is known here and ends with the removal.
	mu      sync.Mutex
	running map[string]map[*Session]struct{} // By device.
	changed chan struct{}                    // Closed at the next change.

	wake chan struct{} // For Run.
}

func New(db *store.DB) *Devices {
	return &Devices{db: db, running: map[string]map[*Session]struct{}{}, changed: make(chan struct{}), wake: make(chan struct{}, 1)}
}

// Changed returns a channel that is closed at the next change of devices or keys.
func (d *Devices) Changed() <-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.changed
}

func (d *Devices) announce() {
	close(d.changed)
	d.changed = make(chan struct{})
}

func digest(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

func idleSince(now time.Time) int64 { return now.Add(-IdleLimit).UnixMilli() }

// NewKey makes a pairing key and replaces the unused one of the same issuer. The
// empty issuer is the server itself, so a browser cannot get in the way of
// someone who recovers access there.
func (d *Devices) NewKey(issuer string) (Key, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var raw [20]byte
	_, _ = rand.Read(raw[:]) // Never fails.
	now := time.Now()
	k := Key{ID: rand.Text(), Key: "pk_" + base32.StdEncoding.EncodeToString(raw[:]), Expires: now.Add(keyLifetime).UnixMilli()}
	err := d.write(func(tx *store.Tx) error {
		if _, err := tx.Exec(`DELETE FROM pairing_keys WHERE issuer IS NULLIF(?, '') OR expires<=?`, issuer, now.UnixMilli()); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO pairing_keys(id, issuer, key, expires) VALUES(?, NULLIF(?, ''), ?, ?)`, k.ID, issuer, digest(k.Key), k.Expires)
		return err
	})
	if err != nil {
		return Key{}, err
	}
	d.announce()
	return k, nil
}

// CancelKey does nothing if the key is not one of this issuer.
func (d *Devices) CancelKey(issuer, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	err := d.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM pairing_keys WHERE issuer=? AND id=?`, issuer, id)
		return err
	})
	if err != nil {
		return err
	}
	d.announce()
	return nil
}

// Pair uses up a key and returns the new device with its session token. It also
// removes the devices that were not used for too long.
func (d *Devices) Pair(key, name string) (Device, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 100 || strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return Device{}, "", ErrName
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	var raw [32]byte
	_, _ = rand.Read(raw[:])
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	now := time.Now()
	v := Device{ID: rand.Text(), Name: name, Created: now.UnixMilli(), LastUsed: now.UnixMilli()}
	var gone []string
	err := d.write(func(tx *store.Tx) error {
		res, err := tx.Exec(`DELETE FROM pairing_keys WHERE key=? AND expires>?
			AND (issuer IS NULL OR issuer IN (SELECT id FROM devices WHERE last_used>?))`, digest(key), now.UnixMilli(), idleSince(now))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return ErrInvalidKey
		}
		if gone, err = deleteDevices(tx, idle, idleSince(now)); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO devices(id, name, token, created, last_used) VALUES(?, ?, ?, ?, ?)`, v.ID, v.Name, digest(token), v.Created, v.LastUsed)
		return err
	})
	if err != nil {
		return Device{}, "", err
	}
	d.end(gone)
	d.announce()
	return v, token, nil
}

// List is what one device may know about all of them.
type List struct {
	Current        string   `json:"current"`
	Devices        []Device `json:"devices"`
	Pending        string   `json:"pending,omitempty"` // ID of its own unused key.
	PendingExpires int64    `json:"pending_expires_at,omitempty"`
}

func (d *Devices) List(current string) (List, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	out := List{Current: current, Devices: []Device{}}
	err := d.db.Read(context.Background(), func(tx *store.Tx) error {
		err := tx.QueryRow(`SELECT id, expires FROM pairing_keys WHERE issuer=? AND expires>?`, current, now.UnixMilli()).Scan(&out.Pending, &out.PendingExpires)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		rows, err := tx.Query(`SELECT id, name, created, last_used FROM devices WHERE last_used>? ORDER BY created, rowid`, idleSince(now))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v Device
			if err := rows.Scan(&v.ID, &v.Name, &v.Created, &v.LastUsed); err != nil {
				return err
			}
			out.Devices = append(out.Devices, v)
		}
		return rows.Err()
	})
	return out, err
}

// Remove signs a device out, now and for good, and ends its requests. An unknown
// ID is not an error.
func (d *Devices) Remove(id string) error { return d.remove(`id=?`, id) }

const idle = `last_used<=?` // With idleSince.

func (d *Devices) remove(which string, arg any) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	var gone []string
	err := d.write(func(tx *store.Tx) (err error) { gone, err = deleteDevices(tx, which, arg); return err })
	if err != nil || len(gone) == 0 {
		return err
	}
	d.end(gone)
	d.announce()
	return nil
}

// deleteDevices also notes that the rest of Core has to hear of it. Call end after the
// commit.
func deleteDevices(tx *store.Tx, which string, arg any) ([]string, error) {
	gone, err := ids(tx.Query(`DELETE FROM devices WHERE `+which+` RETURNING id`, arg))
	if err != nil {
		return nil, err
	}
	for _, id := range gone {
		if _, err := tx.Exec(`INSERT INTO removed_devices(id) VALUES(?)`, id); err != nil {
			return nil, err
		}
	}
	return gone, nil
}

// end ends the requests of deleted devices.
func (d *Devices) end(gone []string) {
	for _, id := range gone {
		for s := range d.running[id] {
			s.cancel(ErrSignedOut)
		}
	}
	if len(gone) > 0 {
		d.wakeRun()
	}
}

// write runs fn in a transaction. It does not depend on the browser's request:
// once begun, a change is made and also takes effect.
func (d *Devices) write(fn func(*store.Tx) error) error {
	return d.db.Write(context.Background(), fn)
}

func ids(rows *sql.Rows, err error) ([]string, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
