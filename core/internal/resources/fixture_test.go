package resources

import (
	"context"
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
)

func require(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

type family struct {
	*Service
	owner, manager, member, child Access
	root, job, helper             team.Subject
	people                        *team.Service
	choice                        accounts.Choice
}

func registry(t *testing.T) *family { return registryAt(t, storetest.Dir(t)) }
func registryAt(t *testing.T, dir string) *family {
	t.Helper()
	ctx := t.Context()
	db, err := store.Open(ctx, dir, events.Schema, accounts.Schema, team.Schema, Schema)
	require(t, err, nil)
	t.Cleanup(func() { db.Close() })
	log := events.New()
	accts := accounts.New(db, log, map[string]accounts.Factory{"test": func(context.Context, provider.Profile) (provider.Provider, error) { return scripted.New(nil), nil }})
	t.Cleanup(func() { accts.Close() })
	account, err := accts.Register(ctx, "test", "Test", storetest.Dir(t))
	require(t, err, nil)
	f := &family{Service: New(db, log, func(*store.Tx, id.Project) (bool, error) { return true, nil }), people: team.New(log), choice: accounts.Choice{Account: account.ID, Model: "model"}}
	require(t, db.Write(ctx, func(tx *store.Tx) error {
		f.root, err = f.people.CreateProject(tx, team.NewProject{Name: "One", Grants: accounts.Grants{account.ID: {"model": {}}}, Manager: team.NewMember{Choice: f.choice, Machine: id.New[id.Machine]()}})
		if err != nil {
			return err
		}
		f.job, err = f.people.CreateMember(tx, f.root, team.NewMember{Name: "worker", Choice: f.choice, Machine: id.New[id.Machine]()})
		if err != nil {
			return err
		}
		f.helper, err = f.people.CreateSubagent(tx, f.job, team.NewSubagent{Name: "helper"})
		return err
	}), nil)
	agent := func(a id.Agent) Access {
		return f.Agent(func(tx *store.Tx) (team.Subject, error) { return team.Find(tx, a) })
	}
	f.owner = f.Owner(f.root.Project)
	f.manager = agent(f.root.Agent)
	f.member = agent(f.job.Agent)
	f.child = agent(f.helper.Agent)
	return f
}

func invoke(ctx context.Context, a Access, r Resource, in Input) (Result, error) {
	v, err := a.Get(ctx, r.ID)
	if err != nil {
		return Result{}, err
	}
	return a.Invoke(ctx, v.Ref, in)
}

const tools = `{"tools":[{"name":"probe","summary":"Run probe","args":"[FLAGS]","details":"Test\nmore","stdin":true},{"name":"info","summary":"Show info"}]}`
