package places

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// Automatic is supplied by Core's configuration, not by a user entering a key.
// A provider has at most one such place on this Core.
type Automatic struct {
	Provider, Name string
	Service        Service
}

// Registry builds connections on demand from the committed credential. A
// network operation keeps the credential it started with; new operations see
// the replacement immediately. No request waits on network I/O in SQLite.
type Registry struct {
	Automatic      *Automatic
	Provider, Name string
	Sizes          []string
	Open           func(string) Service
	Enrollment     string
	Enrolled       func(id.Machine, id.Host) Service
	managed        id.Place
	hardware       atomic.Pointer[Computer]
}

// Entry contains no credential or private endpoint.
type Entry struct {
	ID                     id.Place
	Name, Provider, Kind   string
	Owner, State, Revision string
	Machine                id.Machine
	Managed                bool
	Local                  bool
	Computer               *Computer
	Sizes                  []string
}

type Connection struct {
	Entry
	Service Service
	local   *Registry
}

func (r *Registry) First(tx *store.Tx) (id.Place, error) {
	var p id.Place
	err := tx.QueryRow(`SELECT id FROM places WHERE provider=? AND machine IS NULL ORDER BY rowid LIMIT 1`, r.Provider).Scan(&p)
	if errors.Is(err, sql.ErrNoRows) {
		return "", problem.NotFound
	}
	return p, err
}

// EnsureFirst keeps a disconnected account for an existing template draft.
func (r *Registry) EnsureFirst(tx *store.Tx) (id.Place, error) {
	p, err := r.First(tx)
	if !errors.Is(err, problem.NotFound) {
		return p, err
	}
	p = id.New[id.Place]()
	_, err = tx.Exec(`INSERT INTO places(id,provider,name) VALUES(?,?,?)`, p, r.Provider, r.Name)
	return p, err
}

// Bootstrap runs before any workers. Never replace the account that owns
// existing Machines with an unrelated server key.
func (r *Registry) Bootstrap(tx *store.Tx, key string) error {
	if a := r.Automatic; a != nil {
		if a.Provider == "" || a.Name == "" || a.Service == nil || a.Provider == r.Provider || a.Provider == r.Enrollment {
			return problem.Invalid.Errorf("invalid automatic place")
		}
		// Reuse the same place after restarts, including a name chosen by the owner.
		if _, err := tx.Exec(`INSERT INTO places(id,provider,name,automatic) VALUES(?,?,?,1) ON CONFLICT(provider) WHERE automatic=1 DO NOTHING`, id.New[id.Place](), a.Provider, a.Name); err != nil {
			return err
		}
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return nil
	}
	p, err := r.EnsureFirst(tx)
	if err != nil {
		return err
	}
	var saved string
	if err := tx.QueryRow(`SELECT credential FROM places WHERE id=?`, p).Scan(&saved); err != nil {
		return err
	}
	if saved != "" && saved != key {
		return errors.New("server key conflicts with the connected place")
	}
	if saved == "" {
		if _, err := tx.Exec(`UPDATE places SET credential=?,revision=lower(hex(randomblob(16))) WHERE id=?`, key, p); err != nil {
			return err
		}
	}
	tx.AfterCommit(func() { r.managed = p })
	return nil
}

func (r *Registry) Enroll(tx *store.Tx, m id.Machine, h id.Host) (id.Place, error) {
	p := id.New[id.Place]()
	result, err := tx.Exec(`INSERT INTO places(id,provider,name,machine,host) VALUES(?,?,'Computer',?,?) ON CONFLICT DO NOTHING`, p, r.Enrollment, m, h)
	if err == nil {
		if n, _ := result.RowsAffected(); n == 0 {
			return "", problem.Conflict.Errorf("Machine or Host already attached")
		}
	}
	return p, err
}

func (r *Registry) Get(tx *store.Tx, p id.Place) (Connection, error) {
	var c Connection
	var key string
	var h id.Host
	var automatic bool
	err := tx.QueryRow(`SELECT id,provider,name,owner,revision,credential,automatic,coalesce(machine,''),coalesce(host,'') FROM places WHERE id=?`, p).Scan(&c.ID, &c.Provider, &c.Name, &c.Owner, &c.Revision, &key, &automatic, &c.Machine, &h)
	if errors.Is(err, sql.ErrNoRows) {
		return c, problem.NotFound.Errorf("no such place")
	}
	if err != nil {
		return c, err
	}
	c.State = "connected"
	if automatic {
		c.Kind, c.Managed = "computer", true
		if a := r.Automatic; a != nil && a.Provider == c.Provider {
			c.Service = a.Service
			c.Local = true
			c.local = r
			c.Computer = r.hardware.Load()
		} else {
			c.State = "away"
		}
		return c, nil
	}
	switch c.Provider {
	case r.Provider:
		c.Kind = "sandbox"
		c.Sizes = r.Sizes
		c.Managed = p == r.managed
		if key == "" {
			c.State = "disconnected"
		}
		c.Service = r.Open(key)
	case r.Enrollment:
		c.Kind = "computer"
		c.Service = r.Enrolled(c.Machine, h)
	default:
		return Connection{}, problem.Unavailable.Errorf("unknown place provider")
	}
	return c, nil
}

func (r *Registry) All(tx *store.Tx) ([]id.Place, error) {
	rows, err := tx.Query(`SELECT id FROM places ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []id.Place
	for rows.Next() {
		var p id.Place
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (c Connection) Inspect(ctx context.Context) Entry {
	e := c.Entry
	if c.State == "disconnected" || c.Service == nil {
		return e
	}
	info, err := c.Service.Check(ctx)
	switch {
	case errors.Is(err, problem.Denied):
		e.State = "rejected"
	case errors.Is(err, problem.Offline):
		e.State = "away"
	case err != nil:
		e.State = "unavailable"
	default:
		e.Computer = info.Computer
		if c.local != nil {
			c.local.remember(info.Computer)
		}
		e.Owner = info.Owner
		e.Sizes = info.Sizes
	}
	return e
}

func (r *Registry) Remove(tx *store.Tx, p id.Place) error {
	c, err := r.Get(tx, p)
	if err != nil {
		return err
	}
	if c.Managed {
		return problem.Denied.Errorf("the server supplies this place")
	}
	_, err = tx.Exec(`DELETE FROM places WHERE id=?`, p)
	return err
}

// InspectAll probes independent services in parallel outside the database.
func InspectAll(ctx context.Context, connections []Connection) []Entry {
	out := make([]Entry, len(connections))
	var group sync.WaitGroup
	for i, c := range connections {
		group.Go(func() { out[i] = c.Inspect(ctx) })
	}
	group.Wait()
	return out
}

// Only the stable properties enter the next turn. No agent admission is
// allowed to wait on a place, including when a computer has gone away.
func (r *Registry) remember(hw *Computer) {
	if hw != nil {
		r.hardware.Store(&Computer{System: hw.System, Cores: hw.Cores, Memory: hw.Memory})
	}
}
func (r *Registry) ReadHardware(ctx context.Context) {
	if r.Automatic == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if i, err := r.Automatic.Service.Check(ctx); err == nil {
		r.remember(i.Computer)
	}
}
