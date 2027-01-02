package machines

import (
	"context"
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link"
)

type accountProvider struct {
	places.Service
	live   string
	verify func(string) (string, error)
}

func (p *accountProvider) Verify(_ context.Context, key string) (string, error) { return p.verify(key) }
func (p *accountProvider) SetKey(key string)                                    { p.live = key }

func TestBoatSettings(t *testing.T) {
	ctx := t.Context()
	db := storetest.Open(t, events.Schema, Schema)
	p := &accountProvider{verify: func(key string) (string, error) { return key, nil }}
	s := New(db, events.New(), nil)
	s.place = p
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.loadAccount(ctx, ""))
	a, err := s.CheckBoat(ctx)
	must(err)
	if a.State != "disconnected" || a.Managed || a.Revision == "" {
		t.Fatal(a)
	}
	connected, err := s.ConnectBoat(ctx, a.Revision, " first ")
	must(err)
	must(db.Read(ctx, func(tx *store.Tx) error {
		if n, err := s.log.Head(tx); err != nil || n != 1 {
			t.Error("other tabs do not learn of it", n, err)
		}
		return nil
	}))
	if connected.State != "connected" || p.live != "first" || connected.Revision == a.Revision {
		t.Fatal("failed first connection")
	}
	if _, err := s.ConnectBoat(ctx, connected.Revision, "other"); !errors.Is(err, problem.Conflict) || p.live != "first" {
		t.Fatal("switched account")
	}
	p.verify = func(string) (string, error) { return "", link.ErrUnavailable }
	a, err = s.CheckBoat(ctx)
	must(err)
	if a.State != "unavailable" || p.live != "first" {
		t.Fatal(a)
	}
	p.verify = func(string) (string, error) { return "", link.ErrDenied }
	a, err = s.CheckBoat(ctx)
	must(err)
	if a.State != "rejected" || p.live != "first" {
		t.Fatal(a)
	}
	// A renamed account can rotate only after the old credential confirms it.
	p.verify = func(string) (string, error) { return "renamed", nil }
	a, err = s.ConnectBoat(ctx, a.Revision, "next")
	must(err)
	if a.Name != "renamed" || p.live != "next" {
		t.Fatal("failed rotation")
	}
	again := New(db, events.New(), nil)
	again.place = p
	if err := again.loadAccount(ctx, "mismatch"); err == nil {
		t.Fatal("conflicting environment accepted")
	}
	p.live = ""
	must(again.loadAccount(ctx, ""))
	if p.live != "next" {
		t.Fatal("key not restored")
	}
	if _, err := again.ConnectBoat(ctx, a.Revision, "next"); !errors.Is(err, problem.Conflict) {
		t.Fatal("revision survived restart")
	}
}

func TestServerManagedBoat(t *testing.T) {
	ctx := t.Context()
	db := storetest.Open(t, events.Schema, Schema)
	p := &accountProvider{verify: func(string) (string, error) { return "same", nil }}
	s := New(db, events.New(), nil)
	s.place = p
	if err := s.loadAccount(ctx, "managed"); err != nil {
		t.Fatal(err)
	}
	a, err := s.CheckBoat(ctx)
	if err != nil || !a.Managed {
		t.Fatal(a, err)
	}
	if _, err := s.ConnectBoat(ctx, a.Revision, "different"); !errors.Is(err, problem.Denied) {
		t.Fatal(err)
	}
	a, err = s.ConnectBoat(ctx, a.Revision, "managed")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConnectBoat(ctx, a.Revision, "different"); !errors.Is(err, problem.Denied) {
		t.Fatal(err)
	}
}

func TestConcurrentBoatConnection(t *testing.T) {
	ctx := t.Context()
	db := storetest.Open(t, events.Schema, Schema)
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	p := &accountProvider{verify: func(string) (string, error) { entered <- struct{}{}; <-release; return "user", nil }}
	s := New(db, events.New(), nil)
	s.place = p
	if err := s.loadAccount(ctx, ""); err != nil {
		t.Fatal(err)
	}
	a, err := s.CheckBoat(ctx)
	if err != nil {
		t.Fatal(err)
	}
	end := make(chan error, 2)
	for _, k := range []string{"a", "b"} {
		go func() { _, err := s.ConnectBoat(ctx, a.Revision, k); end <- err }()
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
