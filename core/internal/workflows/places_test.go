package workflows

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
)

func placeSetup(t *testing.T, registry *places.Registry) Places {
	t.Helper()
	db := storetest.Open(t, events.Schema, accounts.Schema, hosts.Schema, places.Schema, machines.Schema, team.Schema)
	log := events.New()
	links, err := hosts.New(db, storetest.Dir(t))
	check(t, err)
	return Places{DB: db, Log: log, Registry: registry, Machines: machines.New(db, log, links, registry), Hosts: links}
}

type accountProbe struct {
	places.Service
	check func() (string, error)
}

func (p accountProbe) Check(context.Context) (places.Info, error) {
	owner, err := p.check()
	return places.Info{Owner: owner}, err
}

func TestPlaceCredentials(t *testing.T) {
	ctx := t.Context()
	r := placestest.Config()
	first, next, other := rand.Text(), rand.Text(), rand.Text()
	var unavailable error
	owner := "old"
	r.Open = func(key string) places.Service {
		return accountProbe{check: func() (string, error) {
			switch key {
			case first:
				return owner, unavailable
			case next:
				return "renamed", nil
			case other:
				return "other", nil
			default:
				return "", problem.Denied
			}
		}}
	}
	s := placeSetup(t, r)
	connect := func(key string) Place {
		a, err := s.Connect(ctx, store.Request{Actor: "owner", Operation: "places/connect", Key: rand.Text()}, r.Provider, "account", key)
		check(t, err)
		return a
	}
	a := connect(first)
	if _, err := s.Edit(ctx, a.ID, a.Revision, nil, &other); !errors.Is(err, problem.Conflict) {
		t.Fatal("wrong owner", err)
	}
	b := connect(other)
	if a.ID == b.ID {
		t.Fatal("second account replaced the first")
	}
	var m id.Machine
	check(t, s.DB.Write(ctx, func(tx *store.Tx) error {
		var err error
		m, err = s.Machines.Reserve(tx, machines.Spec{Place: b.ID, Project: "p"})
		return err
	}))
	if err := s.Remove(ctx, b.ID); !errors.Is(err, problem.Conflict) {
		t.Fatal("removed an account in use", err)
	}
	for _, trial := range []struct {
		err   error
		state string
	}{{problem.Denied, "rejected"}, {problem.Unavailable, "unavailable"}, {nil, "connected"}} {
		unavailable = trial.err
		list, err := s.List(ctx)
		check(t, err)
		if len(list) != 2 || list[0].State != trial.state || list[0].Revision != a.Revision || list[1].Owner != "other" || list[1].Machines != 1 || len(list[1].Projects) != 1 || list[1].Projects[0] != "p" {
			t.Fatal(list)
		}
	}
	st, err := s.Machines.Status(ctx, m)
	check(t, err)
	if st.Place != b.ID {
		t.Fatal("assignment changed")
	}
	owner = "renamed"
	edited, err := s.Edit(ctx, a.ID, a.Revision, nil, &next)
	check(t, err)
	if edited.Owner != "renamed" || edited.Revision == a.Revision {
		t.Fatal(edited)
	}
	unavailable = problem.Denied
	list, err := s.List(ctx)
	check(t, err)
	if list[0].State != "connected" {
		t.Fatal("did not switch to the new credential")
	}
	// Even an idle draft is data; only an explicit clear releases it.
	check(t, s.DB.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO templates(project,place,pending,body) VALUES('p',?,0,'{"state":"idle","script":"echo first","active":false}')`, a.ID)
		return err
	}))
	if err := s.Remove(ctx, a.ID); !errors.Is(err, problem.Conflict) {
		t.Fatal(err)
	}
	check(t, s.DB.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE templates SET body=json_set(body,'$.script','') WHERE place=?`, a.ID)
		return err
	}))
	check(t, s.Remove(ctx, a.ID))
}

func TestConcurrentPlaceConnection(t *testing.T) {
	ctx := t.Context()
	r := placestest.Config()
	s := placeSetup(t, r)
	entered, release := make(chan struct{}, 2), make(chan struct{})
	r.Open = func(string) places.Service {
		return accountProbe{check: func() (string, error) { entered <- struct{}{}; <-release; return "user", nil }}
	}
	end := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := s.Connect(ctx, store.Request{Actor: "owner", Operation: "places/connect", Key: rand.Text()}, r.Provider, "account", rand.Text())
			end <- err
		}()
	}
	<-entered
	<-entered
	close(release)
	one, two := <-end, <-end
	if one != nil {
		one, two = two, one
	}
	if one != nil || !errors.Is(two, problem.Conflict) {
		t.Fatal(one, two)
	}
}

func TestManagedPlace(t *testing.T) {
	ctx := t.Context()
	r := placestest.Config()
	s := placeSetup(t, r)
	key, other := rand.Text(), rand.Text()
	bootstrap := func(key string) error {
		return s.DB.Write(ctx, func(tx *store.Tx) error { return r.Bootstrap(tx, key) })
	}
	check(t, bootstrap(key))
	check(t, bootstrap(key))
	if err := bootstrap(other); err == nil {
		t.Fatal("server displaced existing account")
	}
	list, err := s.List(ctx)
	check(t, err)
	if len(list) != 1 || !list[0].Managed || list[0].State != "connected" {
		t.Fatal(list)
	}
	a := list[0]
	if _, err := s.Edit(ctx, a.ID, a.Revision, nil, &other); !errors.Is(err, problem.Denied) {
		t.Fatal(err)
	}
	if err := s.Remove(ctx, a.ID); !errors.Is(err, problem.Denied) {
		t.Fatal(err)
	}
	// A later start can still recover the saved credential without the environment.
	s.Registry = placestest.Config()
	list, err = s.List(ctx)
	check(t, err)
	if len(list) != 1 || list[0].Managed || list[0].Owner != a.Owner || list[0].ID != a.ID {
		t.Fatal(list)
	}
}

func TestRemoveEnrolledPlace(t *testing.T) {
	ctx := t.Context()
	r := placestest.Config()
	s := placeSetup(t, r)
	key, _, err := ed25519.GenerateKey(nil)
	check(t, err)
	var host id.Host
	check(t, s.DB.Write(ctx, func(tx *store.Tx) error {
		var err error
		host, err = s.Hosts.Register(tx, key)
		if err != nil {
			return err
		}
		_, err = s.Machines.Attach(tx, host)
		return err
	}))
	list, err := s.List(ctx)
	check(t, err)
	if len(list) != 1 || list[0].Machine == "" {
		t.Fatal(list)
	}
	check(t, s.Remove(ctx, list[0].ID))
	check(t, s.DB.Read(ctx, func(tx *store.Tx) error {
		if ok, err := hosts.Registered(tx, host); ok || err != nil {
			t.Fatal("registration survived", err)
		}
		if all, err := r.All(tx); err != nil || len(all) != 0 {
			t.Fatal("stale place", err)
		}
		return nil
	}))
}

func TestAutomaticPlace(t *testing.T) {
	ctx := t.Context()
	r := placestest.Config()
	s := placeSetup(t, r)
	local := &places.Automatic{Provider: "local", Name: "This computer", Service: placestest.NewComputer()}
	start := func(a *places.Automatic) Place {
		r.Automatic = a
		check(t, s.DB.Write(ctx, func(tx *store.Tx) error { return r.Bootstrap(tx, "") }))
		list, err := s.List(ctx)
		check(t, err)
		if len(list) != 1 || !list[0].Managed || list[0].Kind != "computer" {
			t.Fatal(list)
		}
		return list[0]
	}
	a := start(local)
	if a.State != "connected" || a.Machine != "" {
		t.Fatal(a)
	}
	name := "Front desk"
	_, err := s.Edit(ctx, a.ID, a.Revision, &name, nil)
	check(t, err)
	if err = s.Remove(ctx, a.ID); !errors.Is(err, problem.Denied) {
		t.Fatal(err)
	}
	if b := start(nil); b.ID != a.ID || b.State != "away" {
		t.Fatal(b)
	}
	if c := start(local); c.ID != a.ID || c.Name != name || c.State != "connected" {
		t.Fatal(c)
	}
}
