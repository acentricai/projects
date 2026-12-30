package team

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// ErrStale refuses an edit of settings that are not the current ones.
var ErrStale = problem.Conflict.Errorf("this was changed meanwhile")

// Profile is what the owner says about themselves.
type Profile struct {
	Name     string // Empty until setup is finished.
	Timezone string // Never empty.
	Gradient int
	Avatar   string // Picture version, or empty for a gradient.
	Revision int64
}

// EditProfile changes what is not nil.
type EditProfile struct {
	Revision       int64 // The one that the owner saw.
	Name, Timezone *string
	Avatar         *Avatar
}

func GetOwner(tx *store.Tx) (p Profile, err error) {
	err = tx.QueryRow(`SELECT name, timezone, gradient, avatar, revision FROM owner`).Scan(&p.Name, &p.Timezone, &p.Gradient, &p.Avatar, &p.Revision)
	return p, err
}

// EditOwner returns the profile after the edit, or the current one with ErrStale.
func (s *Service) EditOwner(tx *store.Tx, e EditProfile) (Profile, error) {
	old, err := GetOwner(tx)
	if err != nil {
		return Profile{}, err
	}
	if e.Revision != old.Revision {
		return old, ErrStale
	}
	p := old
	if e.Name != nil {
		p.Name = strings.TrimSpace(*e.Name)
		if p.Name == "" || !utf8.ValidString(p.Name) || utf8.RuneCountInString(p.Name) > 100 || strings.ContainsFunc(p.Name, func(r rune) bool { return !unicode.IsPrint(r) }) {
			return Profile{}, problem.Invalid.Errorf("the owner needs a name of 1 to 100 printable characters")
		}
	}
	if e.Timezone != nil {
		if p.Timezone, err = timezone(*e.Timezone); err != nil {
			return Profile{}, err
		}
	}
	if e.Avatar != nil {
		p.Gradient, p.Avatar = e.Avatar.Gradient, e.Avatar.Version
	}
	if p == old {
		return old, nil
	}
	p.Revision++
	var picture []byte
	if e.Avatar != nil {
		picture = e.Avatar.PNG
	}
	if _, err := tx.Exec(`UPDATE owner SET name=?, timezone=?, revision=?, gradient=?, avatar=?, picture=iif(?,?,picture)`,
		p.Name, p.Timezone, p.Revision, p.Gradient, p.Avatar, e.Avatar != nil, picture); err != nil {
		return Profile{}, err
	}
	return p, s.log.Touch(tx, events.Owner, "owner")
}

// timezone checks a name such as "Europe/Berlin". Empty is UTC.
func timezone(name string) (string, error) {
	if name == "" {
		return "UTC", nil
	}
	if len(name) > 100 {
		return "", problem.Invalid.Errorf("the name of a timezone has up to 100 bytes")
	}
	if zone, err := time.LoadLocation(name); err != nil || zone == time.Local {
		return "", problem.Invalid.Errorf("unknown timezone %q", name)
	}
	return name, nil
}
