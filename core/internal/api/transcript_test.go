package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
)

type lookupTool struct{}

func (lookupTool) Definitions(team.Subject) []provider.Tool {
	return []provider.Tool{{Name: "lookup", InputSchema: json.RawMessage(`{"type":"object"}`)}}
}
func (lookupTool) Call(context.Context, loop.Attempt, provider.ToolCall, <-chan struct{}) (provider.ToolResult, error) {
	return provider.ToolResult{Text: "label"}, nil
}
func (lookupTool) Evidence(context.Context, loop.Attempt, provider.ToolCall) (loop.Evidence, error) {
	return "", nil
}

func TestTranscript(t *testing.T) {
	db := storetest.Open(t, events.Schema, accounts.Schema, team.Schema, loop.Schema)
	log := events.New()
	model := scripted.New(func(x *scripted.Turn) {
		x.Call(provider.ToolCall{ID: "one", Name: "lookup"})
		x.Finish("answer to " + x.Config.ID)
	})
	ac := accounts.New(db, log, map[string]accounts.Factory{"scripted": model.Open})
	a, err := ac.Register(t.Context(), "scripted", "Test", storetest.Dir(t))
	check(t, err)
	engine, err := loop.New(t.Context(), db, log, ac)
	check(t, err)
	people := team.New(log)
	choice := accounts.Choice{Account: a.ID, Model: scripted.Model}
	var manager, member, helper, foreign team.Subject
	send := func(tx *store.Tx, to team.Subject) error {
		return engine.Enqueue(tx, to.Agent, loop.Input{Key: "input", Kind: loop.KindSystem, Text: "go", Delivery: team.Direct})
	}
	check(t, db.Write(t.Context(), func(tx *store.Tx) error {
		n := team.NewMember{Machine: id.New[id.Machine](), Choice: choice}
		p := team.NewProject{Name: "One", Grants: accounts.Grants{a.ID: {scripted.Model: {}}}, Manager: n}
		if manager, err = people.CreateProject(tx, p); err != nil {
			return err
		}
		if foreign, err = people.CreateProject(tx, team.NewProject{Name: "Two", Grants: p.Grants, Manager: team.NewMember{Machine: id.New[id.Machine](), Choice: choice}}); err != nil {
			return err
		}
		owner, err := team.Resolve(tx, team.Owner(manager.Project))
		if err != nil {
			return err
		}
		if member, err = people.CreateMember(tx, owner, team.NewMember{Name: "Ada", Machine: id.New[id.Machine](), Choice: choice}); err != nil {
			return err
		}
		if helper, err = people.CreateSubagent(tx, member, team.NewSubagent{Name: "helper"}); err != nil {
			return err
		}
		for _, to := range []team.Subject{member, helper} {
			if err := send(tx, to); err != nil {
				return err
			}
		}
		return nil
	}))
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- engine.Run(ctx, lookupTool{}) }()
	t.Cleanup(func() { stop(); ac.Close(); check(t, <-done) })

	mux := http.NewServeMux()
	for pattern, h := range Transcript(db, engine) {
		mux.HandleFunc(pattern, h)
	}
	read := func(who team.Subject, query string, status int) (out []api.Entry) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", "/v1/projects/"+string(who.Project)+"/members/"+string(who.Member)+"/transcript"+query, nil))
		if w.Code != status {
			t.Fatalf("%s: got %d, want %d: %s", query, w.Code, status, w.Body)
		}
		if status == 200 {
			check(t, json.Unmarshal(w.Body.Bytes(), &out))
		}
		return out
	}
	settled := func(query string) []api.Entry {
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			if all := read(member, query, 200); len(all) == 4 && all[0].Outcome == "committed" {
				return all
			}
		}
		t.Fatal("the turn did not commit")
		return nil
	}
	all, sub := settled(""), settled("?agent="+string(helper.Agent))
	if first := all[0]; first.Provider != "scripted" || first.Session == sub[0].Session || first.Choice.Model != scripted.Model || first.Choice.Account != a.ID || first.Final != 3 || first.Origins == nil || all[3].Origins != nil {
		t.Fatalf("%+v", first)
	}
	for query, want := range map[string][]api.Entry{
		"?limit=2":                all[:2],
		"?kind=tool_call&limit=1": all[1:2], // Counts only what it selects.
		"?after=" + position64(all[0]) + "&through=" + position64(all[2]): all[1:3],
		"?after=" + position64(all[3]):                                    nil,
	} {
		got := read(member, query, 200)
		if len(got) != len(want) {
			t.Fatal(query, got)
		}
		for i := range got {
			if got[i].Position != want[i].Position {
				t.Fatal(query, got)
			}
		}
	}
	for _, query := range []string{"?after=-1", "?after=x", "?limit=0", "?limit=1001", "?through=0", "?kind=secret"} {
		read(member, query, 400)
	}
	read(manager, "?agent="+string(helper.Agent), 404)
	read(member, "?agent="+string(foreign.Agent), 404)
	read(member, "?agent=missing", 404)
	foreign.Member = member.Member
	read(foreign, "", 404)
}

func position64(e api.Entry) string { b, _ := json.Marshal(e.Position); return string(b) }
