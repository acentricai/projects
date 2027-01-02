package app

import (
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/automations"
	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/commands/bash"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/network"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/tools"
	"github.com/acentricai/projects/core/internal/workflows"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/linktest"
	"github.com/acentricai/projects/internal/link/protocol"
)

// Real services, private durable state and explicit barriers. Only the model
// and the computer on the far side of the Host link are fake.
type testHost struct{ host *linktest.Machine }

func (h testHost) Ready(id.Host) (int64, bool)           { return 1, true }
func (h testHost) Machine(id.Host) (link.Machine, error) { return h.host, nil }

type system struct {
	db      *store.DB
	log     *events.Log
	group   *team.Service
	ms      *machines.Service
	ac      *accounts.Service
	engine  *loop.Service
	native  *tools.Native
	host    *linktest.Machine
	account id.Account
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func openSystem(t *testing.T, dir, profile string, play func(*scripted.Turn)) *system {
	t.Helper()
	ctx := t.Context()
	db, err := store.Open(ctx, dir, events.Schema, accounts.Schema, hosts.Schema, places.Schema, machines.Schema, commands.Schema, network.Schema, team.Schema, loop.Schema, messages.Schema, automations.Schema)
	check(t, err)
	t.Cleanup(func() { db.Close() })
	log := events.New()
	s := &system{db: db, log: log, group: team.New(log), host: new(linktest.Machine)}
	s.ms = machines.New(db, log, testHost{s.host}, placestest.Config())
	jobs := commands.New(db, s.ms)
	s.ac = accounts.New(db, log, map[string]accounts.Factory{scripted.Model: func(_ context.Context, p provider.Profile) (provider.Provider, error) {
		return scripted.OpenDisk(p, play)
	}})
	t.Cleanup(s.ac.Close)
	a, err := s.ac.Register(ctx, scripted.Model, "load", profile)
	check(t, err)
	s.account = a.ID
	s.engine, err = loop.New(ctx, db, log, s.ac)
	check(t, err)
	s.native = &tools.Native{DB: db, Loop: s.engine, Jobs: jobs, Bash: bash.New(jobs), Mail: workflows.Mail{DB: db, Log: log, Accounts: s.ac, Team: s.group, Messages: messages.New(log, s.engine)}}
	return s
}

func (s *system) queue(t *testing.T) team.Subject {
	t.Helper()
	var who team.Subject
	check(t, s.db.Write(t.Context(), func(tx *store.Tx) error {
		m, err := s.ms.Attach(tx, "h")
		if err != nil {
			return err
		}
		who, err = s.group.CreateProject(tx, team.NewProject{Name: "test", Grants: accounts.Grants{s.account: {scripted.Model: {}}}, Manager: team.NewMember{Machine: m, Choice: accounts.Choice{Account: s.account, Model: scripted.Model}}})
		if err != nil {
			return err
		}
		if err := s.ms.Assign(tx, m, who.Project); err != nil {
			return err
		}
		return s.engine.Enqueue(tx, who.Agent, loop.Input{Key: "start", Kind: loop.KindSystem, Delivery: team.Direct, Text: "start"})
	}))
	return who
}

func (s *system) start(t *testing.T) func() {
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() {
		ended <- runTogether(cancel, []func() error{
			func() error {
				return s.native.Jobs.Run(ctx, commands.Handlers{Deliver: s.native.Deliver, Activity: work(s.log)})
			},
			func() error { return s.engine.Run(ctx, s.native) },
		})
	}()
	stop := sync.OnceFunc(func() {
		cancel()
		if err := <-ended; err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(stop)
	return stop
}

func wait(t *testing.T, sig <-chan struct{}) {
	t.Helper()
	select {
	case <-sig:
	case <-time.After(10 * time.Second):
		t.Fatal("barrier not reached")
	}
}

func (s *system) await(t *testing.T, a id.Agent, ok func(loop.Status) bool) {
	t.Helper()
	for {
		next := s.log.Next()
		var st loop.Status
		check(t, s.db.Read(t.Context(), func(tx *store.Tx) error {
			states, err := s.engine.Status(tx, []id.Agent{a})
			st = states[a]
			return err
		}))
		if ok(st) {
			return
		}
		wait(t, next)
	}
}

func TestArchiveDuringCommandAdmission(t *testing.T) {
	s := openSystem(t, storetest.Dir(t), storetest.Dir(t), func(x *scripted.Turn) {
		x.Call(provider.ToolCall{ID: "work", Name: "bash", Arguments: []byte(`{"command":"echo running"}`)})
	})
	who := s.queue(t)
	entered, release := faulttest.Block(t, "commands/start/before-claim")
	s.start(t)
	defer release()
	wait(t, entered)
	// The Machine is on loan even though there is no command row yet.
	err := s.db.Write(t.Context(), func(tx *store.Tx) error { return s.ms.Remove(tx, who.Machine) })
	if !errors.Is(err, problem.Conflict) {
		t.Fatalf("removal during acquisition: %v", err)
	}
	check(t, s.db.Write(t.Context(), func(tx *store.Tx) error {
		states, err := s.engine.Status(tx, []id.Agent{who.Agent})
		if err != nil {
			return err
		}
		if err := s.group.SetArchived(tx, who.Agent, true); err != nil {
			return err
		}
		return s.engine.Interrupt(tx, []id.Run{states[who.Agent].Run})
	}))
	release()
	s.await(t, who.Agent, func(st loop.Status) bool { return st.Activity == loop.Archived && st.Run == "" && st.Inputs == 1 })
	rows, err := s.native.Jobs.List(t.Context(), who.Machine)
	check(t, err)
	if len(rows) != 0 || s.host.Starts() != 0 {
		t.Fatal("archived agent ran a command")
	}
	// With the loan returned the opposite order wins. Even a stale holder
	// of the Machine ID cannot acquire it again.
	check(t, s.db.Write(t.Context(), func(tx *store.Tx) error { return s.ms.Remove(tx, who.Machine) }))
	if _, err := s.ms.Acquire(t.Context(), who.Machine); !errors.Is(err, problem.NotFound) {
		t.Fatalf("acquired after removal: %v", err)
	}
}

func TestRevokeGrantDuringTurn(t *testing.T) {
	dir, profile := storetest.Dir(t), storetest.Dir(t)
	started := make(chan struct{}, 1)
	s := openSystem(t, dir, profile, func(x *scripted.Turn) { started <- struct{}{}; <-x.Done() })
	who := s.queue(t)
	reached, release := faulttest.Block(t, "loop/settle/after-uncertain")
	stop := s.start(t)
	defer release()
	wait(t, started)
	check(t, s.db.Write(t.Context(), func(tx *store.Tx) error {
		old, err := team.Grants(tx, who.Project)
		if err != nil {
			return err
		}
		if err = s.group.SetGrants(tx, who.Project, nil); err != nil {
			return err
		}
		return s.engine.GrantsChanged(tx, []id.Agent{who.Agent}, old, nil)
	}))
	wait(t, reached)
	// The cancellation is durable. Close the store before the old driver
	// gets to roll back, forcing the next Core to use WithRecovery.
	check(t, s.db.Close())
	release()
	stop()
	s.ac.Close()
	next := openSystem(t, dir, profile, func(x *scripted.Turn) { t.Error("ran without a grant"); x.Finish("unexpected") })
	inUse := func(want bool) {
		t.Helper()
		check(t, next.db.Write(t.Context(), func(tx *store.Tx) error {
			used, err := loop.InUse(tx, s.account)
			if used != want {
				return errors.New("wrong account removal guard")
			}
			return err
		}))
	}
	inUse(true)
	next.start(t)
	next.await(t, who.Agent, func(st loop.Status) bool { return st.Run == "" && st.Problem == loop.SelectionDenied && st.Inputs == 1 })
	inUse(false)
	check(t, next.db.Read(t.Context(), func(tx *store.Tx) error {
		rows, err := next.engine.Transcript(tx, who.Agent, loop.Window{}, 10)
		if len(rows) != 1 || rows[0].Outcome != "rolled_back" {
			return errors.New("turn did not roll back")
		}
		return err
	}))
}

// A command authenticated on one Host is not a bearer token. After help
// succeeds, archiving either the caller or its parent must still revoke it.
func TestCallerLifetime(t *testing.T) {
	ctx := t.Context()
	s := openSystem(t, storetest.Dir(t), storetest.Dir(t), func(x *scripted.Turn) { t.Error("unexpected model dispatch"); x.Finish("unexpected") })
	links, err := hosts.New(s.db, storetest.Dir(t))
	check(t, err)
	pub, _, err := ed25519.GenerateKey(nil)
	check(t, err)
	var host id.Host
	var parent, child team.Subject
	check(t, s.db.Write(ctx, func(tx *store.Tx) error {
		host, err = links.Register(tx, pub)
		if err != nil {
			return err
		}
		m, err := s.ms.Attach(tx, host)
		if err != nil {
			return err
		}
		choice := accounts.Choice{Account: s.account, Model: scripted.Model}
		manager, err := s.group.CreateProject(tx, team.NewProject{Name: "test", Grants: accounts.Grants{s.account: {scripted.Model: {}}}, Manager: team.NewMember{Machine: id.New[id.Machine](), Choice: choice}})
		if err != nil {
			return err
		}
		parent, err = s.group.CreateMember(tx, manager, team.NewMember{Name: "worker", Machine: m, Choice: choice})
		if err != nil {
			return err
		}
		child, err = s.group.CreateSubagent(tx, parent, team.NewSubagent{Name: "helper"})
		if err != nil {
			return err
		}
		return s.engine.Pause(tx, child.Agent)
	}))
	registry := tools.New()
	callers := tools.Callers{DB: s.db, Jobs: s.native.Jobs, Machines: s.ms}
	check(t, tools.RegisterMessages(registry, callers, s.native.Mail))
	check(t, tools.RegisterProjects(registry, callers, s.group))
	s.start(t)
	st, err := s.native.Jobs.Start(ctx, commands.Spec{Agent: child.Agent, Machine: child.Machine, Kind: commands.Automation, Key: "script", Script: "tools"}, func(*store.Tx) error { return nil })
	check(t, err)
	call := string(st.ID) + "." + string(st.Command.ID)
	try := func(h id.Host, inv string, want int, args ...string) {
		t.Helper()
		result, err := registry.Execute(ctx, h, protocol.Request{Invocation: inv, Args: args})
		check(t, err)
		if result.ExitCode != want {
			t.Fatalf("%v: got exit %d, want %d", args, result.ExitCode, want)
		}
	}
	// Even a valid invocation on a project Machine must not discover or
	// modify the Manager's project settings.
	try(host, call, 2, "help", "project", "get")
	try(host, call, 2, "project", "machine-setup", "get")
	try(host, call, 2, "project", "update", "--description", "unauthorized")
	try("another", call, 2, "help", "message", "send")
	try(host, call+"x", 2, "help", "message", "send")
	for _, who := range []team.Subject{child, parent} {
		try(host, call, 0, "help", "message", "send")
		check(t, s.db.Write(ctx, func(tx *store.Tx) error { return s.group.SetArchived(tx, who.Agent, true) }))
		try(host, call, 2, "message", "send", "parent", "hidden")
		check(t, s.db.Write(ctx, func(tx *store.Tx) error { return s.group.SetArchived(tx, who.Agent, false) }))
	}
	check(t, s.db.Write(ctx, func(tx *store.Tx) error { return links.Disconnect(tx, host) }))
	try(host, call, 2, "help", "message", "send")
	check(t, s.db.Write(ctx, func(tx *store.Tx) error { _, err := links.Register(tx, pub); return err }))
	try(host, call, 0, "help", "message", "send")
	s.host.Finish(st.Command.ID, 0, "")
	final, err := s.native.Jobs.Wait(ctx, st.ID, 5*time.Second)
	check(t, err)
	if !final.Done() {
		t.Fatal("command still running")
	}
	try(host, call, 2, "help", "message", "send")
}

// A reader can be stalled for a long time without holding a transaction.
// Deletion must still see it, and release the Machine once it finishes.
func TestProjectDeletionDuringExport(t *testing.T) {
	s := openSystem(t, storetest.Dir(t), storetest.Dir(t), func(x *scripted.Turn) { x.Finish("answer") })
	who := s.queue(t)
	stop := s.start(t)
	s.await(t, who.Agent, func(st loop.Status) bool { return st.Inputs == 0 && st.Run == "" })
	stop()
	// Use a fresh loop so that only the export, not the turn which made the
	// transcript, could still be active.
	engine, err := loop.New(t.Context(), s.db, s.log, s.ac)
	check(t, err)
	remove := func() error { return s.members(engine).DeleteProject(t.Context(), who.Project, "test") }
	reader, writer := io.Pipe()
	defer reader.Close()
	go func() {
		writer.CloseWithError(engine.Export(t.Context(), who.Agent, loop.Window{}, 0, loop.Markdown, writer))
	}()
	_, err = io.ReadFull(reader, make([]byte, 1))
	check(t, err)
	if err := remove(); !errors.Is(err, problem.Conflict) {
		t.Fatalf("deletion during export: %v", err)
	}
	_, err = io.Copy(io.Discard, reader)
	check(t, err)
	check(t, remove())
}

func (s *system) members(engine *loop.Service) workflows.Members {
	mail := s.native.Mail
	mail.Loop = engine
	mail.Automations = automations.New(s.db, s.log, mail.Messages, s.native.Jobs, s.ms.Ready)
	return workflows.Members{Mail: mail, Machines: s.ms}
}

// A message reopens the Manager after everyone is archived. The next check
// must stop it again, and must include the newly hired member as well.
func TestDeleteWhileRunning(t *testing.T) {
	ctx := t.Context()
	started := make(chan struct{}, 8)
	s := openSystem(t, storetest.Dir(t), storetest.Dir(t), func(x *scripted.Turn) { started <- struct{}{}; <-x.Done() })
	manager := s.queue(t)
	service := s.members(s.engine)
	hire := func(tx *store.Tx, name string) (team.Subject, error) {
		m, err := s.ms.Reserve(tx, machines.Spec{Project: manager.Project})
		if err != nil {
			return team.Subject{}, err
		}
		return s.group.CreateMember(tx, team.Subject{Role: team.Human, Project: manager.Project}, team.NewMember{Name: name, Machine: m, Choice: accounts.Choice{Account: s.account, Model: scripted.Model}})
	}
	check(t, s.db.Write(ctx, func(tx *store.Tx) error {
		member, err := hire(tx, "Member")
		if err != nil {
			return err
		}
		sub, err := s.group.CreateSubagent(tx, member, team.NewSubagent{Name: "helper"})
		if err != nil {
			return err
		}
		for _, a := range []team.Subject{member, sub} {
			if err := s.engine.Enqueue(tx, a.Agent, loop.Input{Key: "start", Kind: loop.KindSystem, Delivery: team.Direct, Text: "start"}); err != nil {
				return err
			}
		}
		return nil
	}))
	at, release := faulttest.Block(t, "workflows/delete/after-archive")
	s.start(t)
	defer release()
	for range 3 {
		wait(t, started)
	}
	removed := make(chan error, 1)
	go func() { removed <- service.DeleteProject(ctx, manager.Project, "test") }()
	wait(t, at)
	check(t, s.db.Write(ctx, func(tx *store.Tx) error {
		all, err := team.Members(tx, manager.Project)
		if err != nil {
			return err
		}
		if len(all) != 2 || !all[0].Archived || !all[1].Archived {
			return errors.New("partial archive")
		}
		_, err = hire(tx, "Late")
		return err
	}))
	_, err := service.SendOwner(ctx, workflows.OwnerMessage{Project: manager.Project, To: manager.Member, Key: "late", Content: "again"})
	check(t, err)
	wait(t, started)
	release()
	check(t, <-removed)
	check(t, s.db.Read(ctx, func(tx *store.Tx) error {
		all, err := team.Members(tx, manager.Project)
		if len(all) != 0 {
			return errors.New("a member survived deletion")
		}
		return err
	}))
}
