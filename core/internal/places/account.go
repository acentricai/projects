package places

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// A checked change holds the credential only between the probe and the write.
// A different revision invalidates it, including a concurrent rename.
type Change struct {
	before           Entry
	name, owner, key string
}

func (r *Registry) Prepare(ctx context.Context, current Connection, name, key *string) (Change, error) {
	c := Change{before: current.Entry, name: current.Name, owner: current.Owner}
	if name == nil && key == nil {
		return c, problem.Invalid.Errorf("supply a name or key")
	}
	if name != nil {
		c.name = strings.TrimSpace(*name)
	}
	if c.name == "" {
		return c, problem.Invalid.Errorf("a place needs a name")
	}
	if key == nil {
		return c, nil
	}
	if current.Managed {
		return c, problem.Denied.Errorf("the server supplies this key")
	}
	if current.Provider != r.Provider {
		return c, problem.Invalid.Errorf("this place does not use a key")
	}
	c.key = strings.TrimSpace(*key)
	if c.key == "" {
		return c, problem.Invalid.Errorf("a key is required")
	}
	info, err := r.Open(c.key).Check(ctx)
	if err != nil {
		return c, err
	}
	if info.Owner == "" {
		return c, problem.Unavailable
	}
	if current.ID != "" && current.State != "disconnected" && !strings.EqualFold(info.Owner, current.Owner) {
		// The account may have been renamed. Its old key must prove that.
		old, err := current.Service.Check(ctx)
		if err != nil && !errors.Is(err, problem.Denied) {
			return c, err
		}
		if !strings.EqualFold(old.Owner, info.Owner) {
			return c, problem.Conflict.Errorf("use a key for the same account")
		}
	}
	c.owner = info.Owner
	return c, nil
}

func (r *Registry) Apply(tx *store.Tx, c Change) (Entry, error) {
	p := c.before.ID
	if p == "" {
		// A disconnected draft belongs to the first account connected here.
		first, err := r.EnsureFirst(tx)
		if err != nil {
			return Entry{}, err
		}
		current, err := r.Get(tx, first)
		if err != nil {
			return Entry{}, err
		}
		if current.State == "disconnected" {
			p = first
		} else {
			p = id.New[id.Place]()
			if _, err := tx.Exec(`INSERT INTO places(id,provider,name) VALUES(?,?,?)`, p, r.Provider, c.name); err != nil {
				return Entry{}, err
			}
		}
	} else {
		current, err := r.Get(tx, p)
		if err != nil {
			return Entry{}, err
		}
		if current.Revision != c.before.Revision {
			return current.Entry, problem.Conflict
		}
	}
	if c.key != "" {
		var duplicate bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM places WHERE provider=? AND id!=? AND (owner=? COLLATE NOCASE OR credential=?))`, r.Provider, p, c.owner, c.key).Scan(&duplicate); err != nil {
			return Entry{}, err
		}
		if duplicate {
			return Entry{}, problem.Conflict.Errorf("this account is already connected")
		}
	}
	_, err := tx.Exec(`UPDATE places SET name=?,owner=?,credential=coalesce(nullif(?,''),credential),revision=? WHERE id=?`, c.name, c.owner, c.key, rand.Text(), p)
	if err != nil {
		return Entry{}, err
	}
	current, err := r.Get(tx, p)
	return current.Entry, err
}
