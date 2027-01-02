package tools

import (
	"context"
	"errors"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
)

// A place may belong to other projects as well. Neither the connection nor
// the account identity is part of the Manager's view.
type placeDetail struct {
	ID           id.Place       `json:"id"`
	Name         string         `json:"name"`
	Kind         string         `json:"kind"`
	Sizes        []string       `json:"sizes"`
	ForMembers   bool           `json:"for_members"`
	YouWorkHere  bool           `json:"you_work_here"`
	CoreRunsHere bool           `json:"core_runs_here"`
	State        string         `json:"state"`
	Computer     *computerStats `json:",inline"`
	Members      []placeMember  `json:"members"`
	ActiveTurns  *int           `json:"active_model_turns,omitzero"`
}

type computerStats struct {
	System     string  `json:"system"`
	Load       float64 `json:"load"`
	Cores      int     `json:"cores"`
	Memory     int64   `json:"memory"`
	MemoryFree int64   `json:"memory_free"`
	Disk       int64   `json:"disk"`
	DiskFree   int64   `json:"disk_free"`
	Others     int     `json:"others"`
}

type placeMember struct {
	ID     id.Member `json:"id"`
	Name   string    `json:"name"`
	Role   team.Role `json:"role"`
	Active []string  `json:"active"`
}

// Removing a grant does not move existing members. Do not disclose a folder
// or assignment at a place that the Manager can no longer inspect.
func (v *overview) setPlace(st machines.Status, visible []workflows.VisiblePlace) {
	for _, p := range visible {
		if p.ID == st.Place {
			v.Place, v.Folder = st.Place, st.Folder
			return
		}
	}
}

func (m Members) listPlaces(ctx context.Context, who workflows.Who, call Call) (any, error) {
	if len(call.Args) != 0 || call.Stdin != nil {
		return nil, errUsage
	}
	return m.placeDetails(ctx, who, "")
}

// Inspect only visible connections and never hold a transaction during a
// probe. Grants or credentials may change while a service is answering.
func (m Members) placeDetails(ctx context.Context, who workflows.Who, only id.Place) ([]placeDetail, error) {
	var connections []places.Connection
	err := m.DB.Read(ctx, func(tx *store.Tx) error {
		by, err := who(tx)
		if err != nil || by.Role != team.Manager {
			return errManager
		}
		visible, err := workflows.VisiblePlaces(tx, m.Machines, by)
		if err != nil {
			return err
		}
		for _, p := range visible {
			if only == "" || p.ID == only {
				connections = append(connections, p.Connection)
			}
		}
		return nil
	})
	if err != nil || len(connections) == 0 {
		return nil, err
	}
	fresh := map[id.Place]places.Entry{}
	for _, e := range places.InspectAll(ctx, connections) {
		fresh[e.ID] = e
	}
	var out []placeDetail
	err = m.DB.Read(ctx, func(tx *store.Tx) error {
		by, err := who(tx)
		if err != nil || by.Role != team.Manager {
			return errManager
		}
		visible, err := workflows.VisiblePlaces(tx, m.Machines, by)
		if err != nil {
			return err
		}
		members, turns, err := m.placeActivity(tx, by.Project, fresh)
		if err != nil {
			return err
		}
		for _, p := range visible {
			e, ok := fresh[p.ID]
			if !ok || p.Revision != e.Revision {
				continue
			}
			v := placeDetail{
				ID: p.ID, Name: p.Name, Kind: p.Kind, Sizes: e.Sizes, State: e.State,
				ForMembers: p.ForMembers, YouWorkHere: p.YouWorkHere, CoreRunsHere: p.CoreRunsHere,
				Members: members[p.ID],
			}
			if p.CoreRunsHere {
				v.ActiveTurns = &turns
			}
			if c := e.Computer; c != nil && e.State == "connected" {
				v.Computer = &computerStats{
					System: c.System, Load: c.Load, Cores: c.Cores,
					Memory: c.Memory, MemoryFree: c.MemoryFree,
					Disk: c.Disk, DiskFree: c.DiskFree, Others: c.Others,
				}
			}
			out = append(out, v)
		}
		return nil
	})
	return out, err
}

// A turn counts on Core even if its Machine belongs to another place. The
// per-place roster, on the other hand, follows the Machine assignment.
func (m Members) placeActivity(tx *store.Tx, project id.Project, fresh map[id.Place]places.Entry) (map[id.Place][]placeMember, int, error) {
	all, err := team.Members(tx, project)
	if err != nil {
		return nil, 0, err
	}
	now, err := m.activity(tx, all)
	if err != nil {
		return nil, 0, err
	}
	turns := 0
	for _, st := range now.loops {
		if st.Phase != "" && st.Phase != loop.Checking {
			turns++
		}
	}
	members := map[id.Place][]placeMember{}
	for _, family := range all {
		if family.Archived {
			continue
		}
		st, err := machines.ProvisionStatus(tx, family.Machine)
		if errors.Is(err, problem.NotFound) {
			continue
		}
		if err != nil {
			return nil, 0, err
		}
		if _, ok := fresh[st.Place]; !ok {
			continue
		}
		v, _ := now.overview(family, nil)
		members[st.Place] = append(members[st.Place], placeMember{family.Member, family.Name, family.Role, v.Active})
	}
	return members, turns, nil
}
