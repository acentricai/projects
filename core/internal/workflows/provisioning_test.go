package workflows

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
)

func TestProvisioning(t *testing.T) {
	for _, by := range []team.Role{team.Manager, team.Human} {
		t.Run("member of "+string(by), func(t *testing.T) { testProvisioning(t, by) })
	}
}

func testProvisioning(t *testing.T, creator team.Role) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	db := storetest.Open(t, events.Schema, accounts.Schema, places.Schema, machines.Schema, team.Schema, loop.Schema)
	log := events.New()
	ms := machines.New(db, log, nil, placestest.Config())
	ac := accounts.New(db, log, map[string]accounts.Factory{scripted.Model: func(context.Context, provider.Profile) (provider.Provider, error) {
		return scripted.New(nil), nil
	}})
	defer ac.Close()
	account, err := ac.Register(ctx, scripted.Model, "test", storetest.Dir(t))
	must(err)
	engine, err := loop.New(ctx, db, log, ac)
	must(err)
	p := Provisioning{Log: log, Machines: ms, Loop: engine}
	group := team.New(log)
	var manager, member team.Subject
	must(db.Write(ctx, func(tx *store.Tx) error {
		m, err := ms.Attach(tx, id.New[id.Host]())
		if err != nil {
			return err
		}
		choice := accounts.Choice{Account: account.ID, Model: scripted.Model}
		manager, err = group.CreateProject(tx, team.NewProject{Name: "test", Manager: team.NewMember{Machine: m, Choice: choice}})
		if err != nil {
			return err
		}
		if err := ms.Assign(tx, m, manager.Project); err != nil {
			return err
		}
		size, err := team.SandboxSize(tx, manager.Project)
		if err != nil || size != "small" {
			return errors.New("wrong initial sandbox size")
		}
		m, err = ms.Reserve(tx, machines.Spec{Project: manager.Project, Size: size})
		if err != nil {
			return err
		}
		by := manager
		if creator == team.Human {
			if by, err = team.Resolve(tx, team.Owner(manager.Project)); err != nil {
				return err
			}
		}
		member, err = group.CreateMember(tx, by, team.NewMember{Name: "worker", Machine: m, Choice: choice})
		if err != nil {
			return err
		}
		return ms.Provision(tx, m)
	}))
	// Restart with an outstanding reservation and no installer. This fails
	// before any external work, and releases a command waiting for readiness.
	must(ms.Start(ctx, machines.Handlers{Finished: p.Finished, Failed: p.Failed, Setup: p.Setup}))
	defer ms.Close()
	for attempt := 1; attempt <= 2; attempt++ {
		if err := ms.WaitReady(ctx, member.Machine); !errors.Is(err, problem.Unavailable) {
			t.Fatalf("waiting on a failed Machine: %v", err)
		}
		seen, err := ms.Status(ctx, member.Machine)
		must(err)
		must(db.Write(ctx, func(tx *store.Tx) error {
			in, err := engine.Inputs(tx, manager.Agent, 0, 10)
			if err != nil || len(in) != attempt || in[0].Delivery != team.Notice || !strings.Contains(in[0].Text, string(member.Member)) {
				return errors.New("expected one notice to the Manager per attempt")
			}
			if attempt == 1 {
				return p.RetrySetup(tx, member, seen, false)
			}
			return p.Finished(tx, member.Machine)
		}))
	}
	// None about its own Machine. While it is stopped itself, the notice waits.
	must(db.Write(ctx, func(tx *store.Tx) error {
		for _, step := range []struct {
			failed id.Machine
			want   int
		}{{manager.Machine, 2}, {member.Machine, 3}} {
			if err := errors.Join(engine.Pause(tx, manager.Agent), p.Failed(tx, step.failed, "setup")); err != nil {
				return err
			}
			if in, err := engine.Inputs(tx, manager.Agent, 0, 10); err != nil || len(in) != step.want {
				return errors.Join(err, errors.New("wrong notices about its own Machine, or while it is paused"))
			}
		}
		return nil
	}))
	must(db.Read(ctx, func(tx *store.Tx) error {
		all, err := log.Journal(tx, manager.Project, 0, 10)
		if err != nil {
			return err
		}
		var edges []events.Type
		for _, e := range all {
			if e.Member == member.Member && (e.Type == events.MachineUnavailable || e.Type == events.MachineRecovered) {
				edges = append(edges, e.Type)
			}
		}
		if len(edges) != 2 || edges[0] != events.MachineUnavailable || edges[1] != events.MachineRecovered {
			return errors.New("expected one outage across attempts, then one recovery")
		}
		return nil
	}))
}
