package app

import (
	"testing"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/linktest"
)

type sampleHosts struct{ host *linktest.Machine }

func (h sampleHosts) Ready(id.Host) (int64, bool)           { return 1, true }
func (h sampleHosts) Machine(id.Host) (link.Machine, error) { return h.host, nil }

func TestMachineSamples(t *testing.T) {
	db := storetest.Open(t, events.Schema, accounts.Schema, team.Schema, places.Schema, machines.Schema)
	log := events.New()
	ac := accounts.New(db, log, map[string]accounts.Factory{"scripted": scripted.New(nil).Open})
	t.Cleanup(ac.Close)
	account, err := ac.Register(t.Context(), "scripted", "test", storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	host := new(linktest.Machine)
	ms := machines.New(db, log, sampleHosts{host}, placestest.Config())
	people := team.New(log)
	sample := machineSamples(ms)
	err = db.Write(t.Context(), func(tx *store.Tx) error {
		choice := accounts.Choice{Account: account.ID, Model: scripted.Model}
		m, err := ms.Attach(tx, id.New[id.Host]())
		if err != nil {
			return err
		}
		manager, err := people.CreateProject(tx, team.NewProject{Name: "test", Manager: team.NewMember{Machine: m, Choice: choice}, Grants: accounts.Grants{choice.Account: {choice.Model: {}}}})
		if err != nil {
			return err
		}
		waiting, err := ms.Reserve(tx, machines.Spec{Size: "small"})
		if err != nil {
			return err
		}
		if _, err = people.CreateMember(tx, manager, team.NewMember{Name: "Pending", Machine: waiting, Choice: choice}); err != nil {
			return err
		}
		other, err := ms.Attach(tx, id.New[id.Host]())
		if err != nil {
			return err
		}
		archived, err := people.CreateMember(tx, manager, team.NewMember{Name: "Archived", Machine: other, Choice: choice})
		if err != nil {
			return err
		}
		if err = people.SetArchived(tx, archived.Agent, true); err != nil {
			return err
		}
		for _, online := range []bool{false, true} {
			host.SetOnline(online)
			rows, err := sample(tx)
			if err != nil {
				return err
			}
			want := events.MachineSample{Project: manager.Project, Member: manager.Member, Machine: m, Existing: true, Ready: online}
			if len(rows) != 1 || rows[0] != want {
				t.Errorf("samples = %+v, want only %+v", rows, want)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
