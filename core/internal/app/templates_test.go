package app

import (
	"context"
	"crypto/ed25519"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/tools"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/linktest"
	"github.com/acentricai/projects/internal/link/protocol"
)

type templateHosts struct{ host *linktest.Machine }

func (h templateHosts) Ready(id.Host) (int64, bool)           { return 1, true }
func (h templateHosts) Machine(id.Host) (link.Machine, error) { return h.host, nil }

// A valid Host and live CLI invocation are not enough: only the Manager
// can see the draft or queue builds, and receives exactly one notice.
func TestTemplateManager(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	db := storetest.Open(t, events.Schema, accounts.Schema, team.Schema, hosts.Schema, places.Schema, machines.Schema, commands.Schema, loop.Schema)
	log := events.New()
	ac := accounts.New(db, log, map[string]accounts.Factory{"scripted": scripted.New(nil).Open})
	defer ac.Close()
	a, err := ac.Register(ctx, "scripted", "Test", storetest.Dir(t))
	check(err)
	engine, err := loop.New(ctx, db, log, nil)
	check(err)
	registry, err := hosts.New(db, storetest.Dir(t))
	check(err)
	group := team.New(log)
	ms := machines.New(db, log, templateHosts{new(linktest.Machine)}, placestest.Config())
	handlers := templateHandlers(nil, engine, ms)
	check(ms.Start(ctx, machines.Handlers{Templates: handlers}))
	defer ms.Close()
	var manager, member, child team.Subject
	bindings := map[id.Machine]id.Host{}
	check(db.Write(ctx, func(tx *store.Tx) error {
		for i := range 2 {
			key, _, err := ed25519.GenerateKey(nil)
			if err != nil {
				return err
			}
			h, err := registry.Register(tx, key)
			if err != nil {
				return err
			}
			m, err := ms.Attach(tx, h)
			if err != nil {
				return err
			}
			bindings[m] = h
			q := team.NewMember{Name: "worker", Machine: m, Choice: accounts.Choice{Account: a.ID, Model: scripted.Model}}
			if i == 0 {
				q.Name = ""
				manager, err = group.CreateProject(tx, team.NewProject{Name: "test", Grants: accounts.Grants{a.ID: {scripted.Model: {}}}, Manager: q})
			} else {
				member, err = group.CreateMember(tx, manager, q)
			}
			if err != nil {
				return err
			}
		}
		child, err = group.CreateSubagent(tx, member, team.NewSubagent{Name: "helper"})
		return err
	}))
	jobs := commands.New(db, ms)
	done := make(chan struct{})
	go func() { defer close(done); _ = jobs.Run(ctx, commands.Handlers{}) }()
	defer func() { cancel(); <-done }()
	r := tools.New()
	callers := tools.Callers{DB: db, Jobs: jobs, Machines: ms}
	check(tools.RegisterTemplates(r, callers))
	check(tools.RegisterProjects(r, callers, group))
	var invocation string
	for _, who := range []team.Subject{manager, member, child} {
		st, err := jobs.Start(ctx, commands.Spec{Key: string(who.Agent), Kind: commands.Automation, Machine: who.Machine, Agent: who.Agent, Script: "true"}, func(*store.Tx) error { return nil })
		check(err)
		req := protocol.Request{Invocation: string(st.ID) + "." + string(st.Command.ID), Args: []string{"project", "template", "get"}}
		result, err := r.Execute(ctx, bindings[who.Machine], req)
		check(err)
		if who.Role == team.Manager {
			invocation = req.Invocation
		}
		if (result.ExitCode == 0) != (who.Role == team.Manager) {
			t.Fatal("wrong permission", who.Role)
		}
	}
	// The first account belongs only to the owner. Its draft, logs and
	// build notices must not leak via the Manager's project commands.
	private, shared := id.New[id.Place](), id.New[id.Place]()
	check(db.Write(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO places(id,provider,name) VALUES(?,'test','Private'),(?,'test','Shared')`, private, shared); err != nil {
			return err
		}
		_, err := ms.ChangeTemplate(tx, manager.Project, machines.TemplateAction{Place: private, Action: "update", Script: new("echo private"), Revision: 1}, "owner", "edit")
		return err
	}))
	grant := func(ids ...id.Place) {
		t.Helper()
		check(db.Write(ctx, func(tx *store.Tx) error {
			p, err := team.ProjectByID(tx, manager.Project)
			if err != nil {
				return err
			}
			_, ok, err := group.EditProject(tx, p.ID, p.Revision, team.ProjectEdit{Places: &ids, Place: shared, Size: new("large")})
			if err == nil && !ok {
				t.Error("grant not saved")
			}
			return err
		}))
	}
	call := func(ok bool, stdin []byte, args ...string) string {
		t.Helper()
		out, err := r.Execute(ctx, bindings[manager.Machine], protocol.Request{Invocation: invocation, Args: append([]string{"project"}, args...), Stdin: stdin})
		check(err)
		if (out.ExitCode == 0) != ok || (!ok && len(out.Stdout) != 0) {
			t.Fatalf("unexpected result for %q: %d %s", args, out.ExitCode, out.Stderr)
		}
		return string(out.Stdout)
	}
	grant(shared, private)
	call(false, nil, "template", "get")
	call(true, []byte("echo shared"), "template", "update", "--place", string(shared))
	if summary := call(true, nil, "get"); strings.Contains(summary, `"size"`) || strings.Contains(summary, `"has_template"`) || !strings.Contains(summary, string(shared)) {
		t.Fatal("ambiguous project settings", summary)
	}
	grant()
	call(false, nil, "template", "get", "--place", string(shared))
	grant(shared)
	for _, action := range []string{"get", "logs", "build", "clear"} {
		call(false, nil, "template", action, "--place", string(private))
	}
	call(false, []byte("echo replaced"), "template", "update", "--place", string(private))
	if view := call(true, nil, "template", "get"); !strings.Contains(view, "echo shared") || strings.Contains(view, "private") {
		t.Fatal("wrong Manager draft", view)
	}
	if summary := call(true, nil, "get"); !strings.Contains(summary, `"size":"large"`) || strings.Contains(summary, string(private)) {
		t.Fatal("wrong place summary", summary)
	}
	check(db.Write(ctx, func(tx *store.Tx) error {
		if err := handlers.Notice(tx, manager.Project, private, "owner-only", "private"); err != nil {
			return err
		}
		for range 2 {
			if err := handlers.Notice(tx, manager.Project, shared, "template:test", "done"); err != nil {
				return err
			}
		}
		if err := handlers.Notice(tx, id.New[id.Project](), "", "deleted", "gone"); err != nil {
			return err
		}
		in, err := engine.Inputs(tx, manager.Agent, 0, 10)
		if err != nil {
			return err
		}
		if len(in) != 1 || in[0].Delivery != team.Notice || in[0].Kind != loop.KindSystem || in[0].Text != "done" {
			t.Error("missing or duplicate Manager notice")
		}
		return nil
	}))
}
