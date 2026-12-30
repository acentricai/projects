package api

import (
	"context"
	"crypto/ed25519"
	"errors"
	"testing"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/network"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
)

func (s *projectTest) deletion(t *testing.T) workflows.Provisioning {
	engine, err := loop.New(t.Context(), s.db, s.log, s.ac)
	check(t, err)
	del := workflows.Provisioning{Log: s.log, Machines: s.ms, Loop: engine}
	for pattern, h := range ProjectDeletion(s.db, s.group, del) {
		s.mux.HandleFunc(pattern, h)
	}
	return del
}

func TestReturnPersonalMachine(t *testing.T) {
	s := projectFixture(t)
	del := s.deletion(t)
	ctx := t.Context()
	links, err := hosts.New(s.db, storetest.Dir(t))
	check(t, err)
	key, _, err := ed25519.GenerateKey(nil)
	check(t, err)
	var host id.Host
	check(t, s.db.Write(ctx, func(tx *store.Tx) error {
		var err error
		host, err = links.Register(tx, key)
		if err != nil {
			return err
		}
		s.in.Size = ""
		s.in.Machine, err = s.ms.Attach(tx, host)
		return err
	}))
	var p api.Project
	s.request(t, "POST", "/v1/projects", "first-project", s.in, 200, &p)
	path := "/v1/projects/" + string(p.ID)
	remove := func(name string, status int) {
		t.Helper()
		s.request(t, "DELETE", path, "", api.DeleteProject{Name: name}, status, nil)
	}
	remove("", 400)
	remove(p.Name+" ", 409)
	net := network.New(s.db, s.ms, nil)
	hostname, err := net.Expose(ctx, host, network.Port{Number: 9000})
	check(t, err)
	lease, err := s.ms.Acquire(ctx, s.in.Machine)
	check(t, err)
	remove(p.Name, 429)
	check(t, s.db.Write(ctx, lease.HoldCommand))
	lease.Release()
	remove(p.Name, 409)
	check(t, s.db.Write(ctx, func(tx *store.Tx) error {
		if err := s.ms.ReleaseCommand(tx, s.in.Machine); err != nil {
			return err
		}
		return s.log.Record(tx, events.Event{Type: events.MemberIdle, Project: p.ID, Member: p.Manager})
	}))
	rollback := errors.New("abort deletion")
	err = s.db.Write(ctx, func(tx *store.Tx) error {
		if err := del.DeleteProject(tx, s.group, p.ID, p.Name); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	ports, err := net.List(ctx, host)
	check(t, err)
	if ports.Hostname != hostname || len(ports.Ports) != 1 {
		t.Fatal("rollback lost the binding")
	}
	remove(p.Name, 204)
	if net.Allowed(ctx, host) {
		t.Fatal("released Machine retained network access")
	}
	s.request(t, "GET", path, "", nil, 404, nil)
	s.request(t, "POST", "/v1/projects", "first-project", s.in, 404, nil)
	check(t, s.db.Read(ctx, func(tx *store.Tx) error {
		history, err := s.log.Journal(tx, p.ID, 0, 20)
		if len(history) != 0 {
			return errors.New("left events behind")
		}
		return err
	}))
	// Assign the same computer to another project. Retrying deletion of the
	// first must not release this assignment or expose the old ports.
	s.request(t, "POST", "/v1/projects", "second", s.in, 200, nil)
	remove(p.Name, 204)
	ports, err = net.List(ctx, host)
	check(t, err)
	if ports.Hostname == hostname || len(ports.Ports) != 0 {
		t.Fatal("reused a previous project's network")
	}
}

func TestDeleteSandboxProject(t *testing.T) {
	s := projectFixture(t)
	del := s.deletion(t)
	var p api.Project
	s.request(t, "POST", "/v1/projects", "booking", s.in, 200, &p)
	remove := func(status int) {
		t.Helper()
		s.request(t, "DELETE", "/v1/projects/"+string(p.ID), "", api.DeleteProject{Name: p.Name}, status, nil)
	}
	remove(409) // Provisioning, before the worker starts.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var manager team.Subject
	check(t, s.db.Read(ctx, func(tx *store.Tx) (err error) {
		manager, err = team.Primary(tx, p.ID, "")
		return err
	}))
	check(t, s.ms.Start(ctx, machines.Handlers{Failed: del.Failed}))
	err := s.ms.WaitReady(ctx, manager.Machine)
	s.ms.Close() // Leave cleanup for a future worker.
	if err == nil || ctx.Err() != nil {
		t.Fatal("expected the missing installer to fail")
	}
	var other id.Machine
	check(t, s.db.Write(ctx, func(tx *store.Tx) (err error) {
		other, err = s.ms.Reserve(tx, machines.Spec{Project: p.ID})
		return err
	}))
	remove(429) // A Machine remains even though no other member does.
	check(t, s.db.Write(ctx, func(tx *store.Tx) error { return s.ms.Remove(tx, other) }))
	// Keep this attempt inside a transaction we deliberately roll back so
	// we can continue testing the same retirement without deleting a member.
	checkBusy := s.db.Write(ctx, func(tx *store.Tx) error {
		choice, _, _, err := team.Assignment(tx, manager.Agent)
		if err != nil {
			return err
		}
		member, err := s.group.CreateMember(tx, manager, team.NewMember{Name: "retained", Machine: id.New[id.Machine](), Choice: choice})
		if err != nil {
			return err
		}
		if err := s.group.SetArchived(tx, member.Agent, true); err != nil {
			return err
		}
		return del.DeleteProject(tx, s.group, p.ID, p.Name)
	})
	if !errors.Is(checkBusy, problem.Busy) {
		t.Fatalf("archived member did not prevent deletion: %v", checkBusy)
	}
	check(t, s.db.Write(ctx, func(tx *store.Tx) error {
		return del.Loop.Enqueue(tx, manager.Agent, loop.Input{Key: "pending", Kind: loop.KindSystem, Delivery: team.Notice, Text: "pending"})
	}))
	remove(429)
	check(t, s.db.Write(ctx, func(tx *store.Tx) error { return del.Loop.Pause(tx, manager.Agent) }))
	remove(204)
	check(t, s.db.Read(ctx, func(tx *store.Tx) error {
		st, err := machines.ProvisionStatus(tx, manager.Machine)
		if st.State != machines.Removing {
			return errors.New("owned Machine has no durable removal intent")
		}
		return err
	}))
}
