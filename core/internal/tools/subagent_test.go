package tools

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/commands/bash"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/linktest"
	"github.com/acentricai/projects/internal/link/protocol"
)

func TestSubagentArguments(t *testing.T) {
	for _, args := range [][]string{
		{}, {"--message", " "}, {"--message", "first", "--message", "second"}, {"--message", "hi", "--name="}, {"--message", "hi", "--reasoning="},
		{"--message", "hi", "--account", "random"}, {"--message", "hi", "--instructions", "prompt"},
		{"--message", "hi", "--idempotency-key", "retry"}, {"--message", "hi", "--attachment", "x"},
	} {
		if _, _, err := childOptions(args, nil, true); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
	if _, _, err := childOptions([]string{"--message", "hi"}, []byte("also"), true); err == nil {
		t.Fatal("accepted two briefs")
	}
	if _, _, err := childOptions([]string{"--message", "hi"}, nil, false); err == nil {
		t.Fatal("accepted a brief on update")
	}
}

type childHost struct{ machine link.Machine }

func (h childHost) Ready(id.Host) (int64, bool)           { return 1, true }
func (h childHost) Machine(id.Host) (link.Machine, error) { return h.machine, nil }

// A real registered command authorizes each CLI request. Have the child
// start its own command on the same Host: it cannot borrow the parent role.
func TestSubagentCLI(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	dir := storetest.Dir(t)
	open := func() *store.DB {
		db, err := store.Open(t.Context(), dir, events.Schema, accounts.Schema, hosts.Schema, places.Schema, machines.Schema, commands.Schema, team.Schema, loop.Schema, messages.Schema)
		check(err)
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	db := open()
	log := events.New()
	turns := make(chan *scripted.Turn, 1)
	ac := accounts.New(db, log, map[string]accounts.Factory{"scripted": scripted.New(func(turn *scripted.Turn) { turns <- turn }).Open})
	acct, err := ac.Register(ctx, "scripted", "Test", storetest.Dir(t))
	check(err)
	hs, err := hosts.New(db, storetest.Dir(t))
	check(err)
	key, _, err := ed25519.GenerateKey(nil)
	check(err)
	ms := machines.New(db, log, childHost{&linktest.Machine{}}, placestest.Config())
	group := team.New(log)
	var host id.Host
	var parent team.Subject
	check(db.Write(ctx, func(tx *store.Tx) error {
		var err error
		host, err = hs.Register(tx, key)
		if err != nil {
			return err
		}
		m, err := ms.Attach(tx, host)
		if err != nil {
			return err
		}
		c := accounts.Choice{Account: acct.ID, Model: scripted.Model}
		mgr, err := group.CreateProject(tx, team.NewProject{Name: "test", Manager: team.NewMember{Machine: id.New[id.Machine](), Choice: c}, Grants: accounts.Grants{acct.ID: {scripted.Model: {}}}})
		if err != nil {
			return err
		}
		parent, err = group.CreateMember(tx, mgr, team.NewMember{Name: "parent", Machine: m, Choice: c, Cwd: "~/work"})
		return err
	}))
	engine, err := loop.New(ctx, db, log, ac)
	check(err)
	mail, err := messages.Open(ctx, db, log, engine, ms, storetest.Dir(t))
	check(err)
	post := workflows.Mail{DB: db, Log: log, Accounts: ac, Team: group, Loop: engine, Messages: mail}
	jobs := commands.New(db, ms)
	native := &Native{DB: db, Jobs: jobs, Bash: bash.New(jobs), Loop: engine, Mail: post}
	registry := New()
	check(RegisterSubagents(registry, Callers{DB: db, Jobs: jobs, Machines: ms}, workflows.Members{Mail: post, Machines: ms}))
	var wg sync.WaitGroup
	stop := sync.OnceFunc(func() { cancel(); ac.Close(); wg.Wait() })
	t.Cleanup(stop)
	wg.Go(func() { _ = jobs.Run(ctx, commands.Handlers{Deliver: native.Deliver}) })
	wg.Go(func() { _ = engine.Run(ctx, native) })
	st, err := jobs.Start(ctx, commands.Spec{Key: "parent", Kind: commands.AgentBash, Machine: parent.Machine, Agent: parent.Agent, Script: "tools"}, func(*store.Tx) error { return nil })
	check(err)
	invoke := func(st commands.Status, stdin []byte, args ...string) protocol.Result {
		t.Helper()
		r, err := registry.Execute(ctx, host, protocol.Request{Args: append([]string{"subagent"}, args...), Invocation: string(st.ID) + "." + string(st.Command.ID), Stdin: stdin})
		check(err)
		return r
	}
	parse := func(r protocol.Result, dest any) {
		t.Helper()
		if r.ExitCode != 0 {
			t.Fatalf("CLI: %s", r.Stderr)
		}
		check(json.Unmarshal(r.Stdout, dest))
	}
	row := func(args ...string) childRow {
		t.Helper()
		var item childRow
		parse(invoke(st, nil, args...), &item)
		return item
	}
	var created childRow
	parse(invoke(st, []byte("test delegation"), "create", "--name", "scout"), &created)
	if created.ID == "" || created.Name != "scout" {
		t.Fatal(created)
	}
	var turn *scripted.Turn
	select {
	case turn = <-turns:
		result := turn.Call(provider.ToolCall{ID: "work", Name: "bash", Arguments: json.RawMessage(`{"command":"sleep 20","wait":0}`)})
		if len(result) != 1 || result[0].IsError {
			t.Fatal("child dispatch failed", result)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var detail childDetails
	parse(invoke(st, nil, "get", string(created.ID)), &detail)
	if detail.Cwd != "~/work" || detail.ActiveChoice == nil || detail.Phase == nil || len(detail.Commands) != 1 || detail.Commands[0].Command != "sleep 20" || !detail.Commands[0].Background || strings.Join(detail.Active, ",") != "agent,background_commands" {
		t.Fatalf("wrong live view: %+v", detail)
	}
	all, err := jobs.List(ctx, parent.Machine)
	check(err)
	if len(all) != 2 || all[1].Agent != created.ID || invoke(all[1], nil, "list").ExitCode == 0 {
		t.Fatal("child can manage its own siblings")
	}
	// Core cannot settle the turn of the child, and its parent continues without it.
	if detail.Stuck != "" {
		t.Fatal("a turn that runs is not stuck", detail.Stuck)
	}
	turn.Lose(provider.NativeRunUnknown, "")
	for detail.Stuck == "" {
		time.Sleep(time.Millisecond)
		detail = childDetails{}
		parse(invoke(st, nil, "get", "scout"), &detail)
	}
	if string(detail.Stuck) != turn.Request.RunID {
		t.Fatal(detail.Stuck)
	}
	for _, args := range [][]string{{"abandon", "scout"}, {"abandon", "scout", "--turn", "other"}, {"abandon", "nobody", "--turn", string(detail.Stuck)}} {
		if invoke(st, nil, args...).ExitCode == 0 {
			t.Error("accepted", args)
		}
	}
	if got := row("abandon", "scout", "--turn", string(detail.Stuck)); got.ID != created.ID || got.Error != "" {
		t.Fatal(got)
	}
	for next := range turns {
		if next.Config.ID != turn.Config.ID && strings.Contains(next.Request.Input, "test delegation") {
			break // The other one is of the parent, which has heard that the child stopped.
		}
	}
	if !row("pause", "scout").Paused || !row("archive", "scout").Archived {
		t.Fatal("control did not stick")
	}
	if invoke(st, nil, "resume", "scout").ExitCode == 0 {
		t.Fatal("resumed archived child")
	}
	var list []childRow
	parse(invoke(st, nil, "list"), &list)
	if len(list) != 0 {
		t.Fatal(list)
	}
	parse(invoke(st, nil, "list", "--archived"), &list)
	if len(list) != 1 || !list[0].Paused || !list[0].Archived {
		t.Fatal(list)
	}
	if r := row("update", "scout", "--name", "new"); r.ID != created.ID || r.Name != "new" {
		t.Fatal(r)
	}
	if r := row("unarchive", "new"); r.Archived || !r.Paused || !strings.Contains(strings.Join(r.Active, ","), "background_commands") {
		t.Fatal(r)
	}
	if row("resume", "new").Paused {
		t.Fatal("still paused")
	}
	row("pause", "new")
	row("archive", "new")
	stop()
	check(db.Close())

	// Reopen the private state with no running provider. Neither the name,
	// the opening input nor either gate depends on an in-memory object.
	reopened := open()
	fresh, err := loop.New(t.Context(), reopened, events.New(), nil)
	check(err)
	check(reopened.Read(t.Context(), func(tx *store.Tx) error {
		child, err := team.Child(tx, parent, "new")
		if err != nil {
			return err
		}
		status, err := fresh.Status(tx, []id.Agent{child.Agent})
		if err != nil {
			return err
		}
		inputs, err := fresh.Inputs(tx, child.Agent, 0, 10)
		if err != nil {
			return err
		}
		if child.Agent != created.ID || !child.Archived || !status[child.Agent].Paused || len(inputs) != 1 || inputs[0].Text != "test delegation" {
			t.Fatal("lost state on restart", child, status, len(inputs))
		}
		return nil
	}))
}

// A refusal can be checked before its reset. Neither a provider wait nor a
// choice waiting for an explicit resume is a stopped agent error.
func TestSubagentLimit(t *testing.T) {
	now := time.Now().UTC()
	child := team.ChildInfo{Agent: id.New[id.Agent]()}
	st := loop.Status{Waiting: loop.Limit, Problem: loop.LimitReached, WaitReason: "usage", NextCheck: now.Add(time.Minute), Until: now.Add(time.Hour)}
	row := childSummary(child, st, false)
	info := detailsOfChild(row, child, st, nil)
	if row.WaitingFor != "provider_limit" || row.Error != "" || info.Error != nil || info.NextCheck != st.NextCheck || info.ResumeAt != st.Until || info.WaitReason != "usage" {
		t.Fatal(info)
	}
	st = loop.Status{Waiting: loop.Ready}
	if v := childSummary(child, st, false); v.WaitingFor != "manual_resume" || v.Error != "" {
		t.Fatal(v)
	}
}
