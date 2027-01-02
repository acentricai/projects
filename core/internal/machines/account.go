package machines

import (
	"context"
	"errors"
	"slices"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

func (s *Service) defaultPlace(tx *store.Tx) (id.Place, error) { return s.registry.First(tx) }

func (s *Service) ensureDefaultPlace(tx *store.Tx) (id.Place, error) {
	return s.registry.EnsureFirst(tx)
}

func (s *Service) Connected(tx *store.Tx) (bool, error) {
	p, err := s.defaultPlace(tx)
	if errors.Is(err, problem.NotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	c, err := s.registry.Get(tx, p)
	return c.State == "connected", err
}

func (s *Service) size(tx *store.Tx, p id.Place, size string) (string, error) {
	c, err := s.registry.Get(tx, p)
	if err != nil {
		return "", err
	}
	if c.Machine != "" {
		return "", problem.Invalid.Errorf("this place already has its Machine")
	}
	if size == "" && len(c.Sizes) != 0 {
		return c.Sizes[0], nil
	}
	if size != "" && !slices.Contains(c.Sizes, size) {
		return "", problem.Invalid.Errorf("unknown size for this place")
	}
	return size, nil
}

func (s *Service) connection(ctx context.Context, p id.Place) (places.Service, error) {
	var c places.Connection
	err := s.db.Read(ctx, func(tx *store.Tx) error { var err error; c, err = s.registry.Get(tx, p); return err })
	if err == nil && c.Service == nil {
		return nil, problem.Offline
	}
	return c.Service, err
}

func (s *Service) machinePlace(ctx context.Context, m id.Machine) (places.Service, error) {
	var c places.Connection
	err := s.db.Read(ctx, func(tx *store.Tx) error {
		var p id.Place
		if err := tx.QueryRow(`SELECT place FROM machines WHERE id=?`, m).Scan(&p); err != nil {
			return err
		}
		var err error
		c, err = s.registry.Get(tx, p)
		return err
	})
	if err == nil && c.Service == nil {
		return nil, problem.Offline
	}
	return c.Service, err
}

// Usage counts Machines and identifies all projects that also need this
// place for a template, including any unfinished cleanup.
func (s *Service) Usage(tx *store.Tx, p id.Place) (int, []id.Project, error) {
	var count int
	if err := tx.QueryRow(`SELECT count(*) FROM machines WHERE place=?`, p).Scan(&count); err != nil {
		return 0, nil, err
	}
	rows, err := tx.Query(`SELECT project FROM machines WHERE place=? AND project!='' UNION SELECT project FROM templates WHERE place=? AND NOT (`+clearedTemplate+`) ORDER BY project`, p, p)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	var projects []id.Project
	for rows.Next() {
		var project id.Project
		if err := rows.Scan(&project); err != nil {
			return 0, nil, err
		}
		projects = append(projects, project)
	}
	return count, projects, rows.Err()
}

// A cleared template keeps its revision to fence stale edits. It is not a
// draft or a live lease and can go when the place itself is removed.
const clearedTemplate = `pending=0 AND body->>'state'='idle' AND body->>'script'='' AND body->>'active'=0`

func (s *Service) DropTemplateRevisions(tx *store.Tx, p id.Place) error {
	_, err := tx.Exec(`DELETE FROM templates WHERE place=? AND `+clearedTemplate, p)
	return err
}
func (s *Service) Size(tx *store.Tx, p id.Place, size string) (string, error) {
	return s.size(tx, p, size)
}
func (s *Service) Place(tx *store.Tx, p id.Place) (places.Connection, error) {
	return s.registry.Get(tx, p)
}
func (s *Service) First(tx *store.Tx) (id.Place, error)       { return s.defaultPlace(tx) }
func (s *Service) EnsureFirst(tx *store.Tx) (id.Place, error) { return s.ensureDefaultPlace(tx) }
