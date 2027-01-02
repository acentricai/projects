package workflows

import (
	"context"
	"errors"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

type Places struct {
	DB       *store.DB
	Log      *events.Log
	Registry *places.Registry
	Machines *machines.Service
	Hosts    *hosts.Service
}

type Place struct {
	places.Entry
	Machines int
	Projects []id.Project
}

func (s Places) view(tx *store.Tx, e places.Entry) (Place, error) {
	n, projects, err := s.Machines.Usage(tx, e.ID)
	return Place{e, n, projects}, err
}

func (s Places) List(ctx context.Context) ([]Place, error) {
	var connections []places.Connection
	var out []Place
	err := s.DB.Read(ctx, func(tx *store.Tx) error {
		ids, err := s.Registry.All(tx)
		if err != nil {
			return err
		}
		for _, p := range ids {
			c, err := s.Registry.Get(tx, p)
			if err != nil {
				return err
			}
			item, err := s.view(tx, c.Entry)
			if err != nil {
				return err
			}
			connections = append(connections, c)
			out = append(out, item)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i, e := range places.InspectAll(ctx, connections) {
		out[i].Entry = e
	}
	return out, nil
}

func (s Places) Connect(ctx context.Context, req store.Request, provider, name, key string) (out Place, err error) {
	var found bool
	replay := func(tx *store.Tx) error {
		var result string
		result, found, err = store.Replay(tx, req)
		if err != nil || !found {
			return err
		}
		c, err := s.Registry.Get(tx, id.Place(result))
		if err != nil {
			return err
		}
		out, err = s.view(tx, c.Entry)
		return err
	}
	if err = s.DB.Read(ctx, replay); err != nil || found {
		return out, err
	}
	if provider != s.Registry.Provider {
		return out, problem.Invalid.Errorf("unknown service")
	}
	change, err := s.Registry.Prepare(ctx, places.Connection{Entry: places.Entry{Provider: provider}}, &name, &key)
	if err != nil {
		return out, err
	}
	err = s.DB.Write(ctx, func(tx *store.Tx) error {
		if err := replay(tx); err != nil || found {
			return err
		}
		out, err = s.apply(tx, change)
		if err != nil {
			return err
		}
		return store.Save(tx, req, string(out.ID))
	})
	return out, err
}

func (s Places) apply(tx *store.Tx, c places.Change) (Place, error) {
	e, err := s.Registry.Apply(tx, c)
	if err != nil && e.ID == "" {
		return Place{}, err
	}
	if err == nil {
		if err := s.Backfill(tx); err != nil {
			return Place{}, err
		}
	}
	out, readErr := s.view(tx, e)
	if readErr != nil {
		return Place{}, readErr
	}
	if err != nil {
		return out, err
	}
	return out, s.Log.Touch(tx, events.Machine, string(e.ID))
}

func (s Places) Edit(ctx context.Context, p id.Place, revision string, name, key *string) (out Place, err error) {
	var c places.Connection
	err = s.DB.Read(ctx, func(tx *store.Tx) error {
		c, err = s.Registry.Get(tx, p)
		if err != nil {
			return err
		}
		if c.Revision != revision {
			out, err = s.view(tx, c.Entry)
			if err != nil {
				return err
			}
			return problem.Conflict
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	change, err := s.Registry.Prepare(ctx, c, name, key)
	if err != nil {
		return out, err
	}
	err = s.DB.Write(ctx, func(tx *store.Tx) error { out, err = s.apply(tx, change); return err })
	return out, err
}

func (s Places) Remove(ctx context.Context, p id.Place) error {
	return s.DB.Write(ctx, func(tx *store.Tx) error {
		c, err := s.Registry.Get(tx, p)
		if errors.Is(err, problem.NotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if c.Machine != "" {
			h, err := s.Machines.RemovePersonal(tx, c.Machine)
			if err != nil {
				return err
			}
			return s.Hosts.Disconnect(tx, h)
		}
		v, err := s.view(tx, c.Entry)
		if err != nil {
			return err
		}
		if v.Machines != 0 || len(v.Projects) != 0 {
			return problem.Conflict.Errorf("this place is still used by Machines or templates")
		}
		if err := s.Machines.DropTemplateRevisions(tx, p); err != nil {
			return err
		}
		if err := s.Registry.Remove(tx, p); err != nil {
			return err
		}
		return s.Log.Touch(tx, events.Machine, string(p))
	})
}

// Backfill runs alongside Bootstrap and whenever a credential is connected.
// A draft without credentials cannot give a project a usable place.
func (s Places) Backfill(tx *store.Tx) error {
	p, err := s.Registry.First(tx)
	if errors.Is(err, problem.NotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	c, err := s.Registry.Get(tx, p)
	if err != nil {
		return err
	}
	if c.State == "disconnected" {
		return nil
	}
	return team.BackfillPlaces(tx, p)
}
