package workflows

import (
	"context"
	"errors"

	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

type Personal struct {
	DB       *store.DB
	Machines *machines.Service
	Hosts    *hosts.Service
	Links    *hosts.Links
}

type PersonalMachine struct {
	ID                id.Machine
	Name, OS, Arch    string
	Online, Available bool
	Project           id.Project
}

func (p Personal) List(ctx context.Context) ([]PersonalMachine, error) {
	var attached []machines.Personal
	err := p.DB.Read(ctx, func(tx *store.Tx) error {
		var err error
		attached, err = p.Machines.PersonalComputers(tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	var list []PersonalMachine
	for _, a := range attached {
		m := PersonalMachine{ID: a.ID, Project: a.Project}
		if machine, err := p.Hosts.Machine(a.Host); err == nil {
			info := machine.Info()
			m.Name, m.OS, m.Arch = info.Hostname, info.OS, info.Arch
			_, m.Online = p.Hosts.Ready(a.Host)
			m.Available = m.Online && !a.Busy && a.Project == ""
		}
		if m.Name == "" {
			m.Name = "Machine " + string(a.ID)[2:8]
		}
		list = append(list, m)
	}
	return list, nil
}

func (p Personal) Disconnect(ctx context.Context, m id.Machine) error {
	return p.DB.Write(ctx, func(tx *store.Tx) error {
		h, err := p.Machines.RemovePersonal(tx, m)
		if errors.Is(err, problem.NotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		return p.Hosts.Disconnect(tx, h)
	})
}

func (p Personal) Complete(ctx context.Context, token string, reg hosts.Registration, update bool) error {
	return p.Links.Complete(ctx, token, reg, update, p.Machines.AttachAt)
}
