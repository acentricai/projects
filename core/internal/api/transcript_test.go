package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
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
func (lookupTool) SaveTranscript(_ context.Context, _ team.Subject, write func(io.Writer) error) error {
	return write(io.Discard)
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
	export := func(who team.Subject, query string, status int) string {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", "/v1/projects/"+string(who.Project)+"/members/"+string(who.Member)+"/transcript/export"+query, nil))
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: got %d, want %d: %s", query, w.Code, status, w.Body)
		}
		return w.Body.String()
	}
	// A line of the export is the entry that the other route returns.
	lines := strings.SplitAfter(export(member, "?format=jsonl", 200), "\n")
	if len(lines) != 5 {
		t.Fatal(lines)
	}
	for i, line := range lines[:4] {
		got, want := map[string]any{}, map[string]any{}
		data, err := json.Marshal(all[i])
		check(t, errors.Join(err, json.Unmarshal([]byte(line), &got), json.Unmarshal(data, &want)))
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got  %v\nwant %v", got, want)
		}
	}
	if part := export(member, "?format=jsonl&after="+position64(all[0])+"&through="+position64(all[2]), 200); part != lines[1]+lines[2] {
		t.Fatal(part)
	}
	if text := export(member, "?format=markdown&agent="+string(helper.Agent), 200); !strings.Contains(text, sub[0].Session) || strings.Contains(text, all[0].Session) {
		t.Fatal(text)
	}
	for _, query := range []string{"", "?format=raw", "?format=jsonl&limit=2", "?format=jsonl&kind=tool_call", "?format=jsonl&after=-1"} {
		export(member, query, 400)
	}
	export(member, "?format=jsonl&agent="+string(foreign.Agent), 404)

	broken := &brokenWriter{ResponseRecorder: httptest.NewRecorder(), left: 1}
	func() {
		defer func() {
			if recover() != http.ErrAbortHandler {
				t.Error("a broken export looks complete")
			}
		}()
		mux.ServeHTTP(broken, httptest.NewRequest("GET", "/v1/projects/"+string(member.Project)+"/members/"+string(member.Member)+"/transcript/export?format=jsonl", nil))
	}()
	read(manager, "?agent="+string(helper.Agent), 404)
	read(member, "?agent="+string(foreign.Agent), 404)
	read(member, "?agent=missing", 404)
	foreign.Member = member.Member
	read(foreign, "", 404)
}

func position64(e api.Entry) string { b, _ := json.Marshal(e.Position); return string(b) }

// brokenWriter loses the connection after a few writes.
type brokenWriter struct {
	*httptest.ResponseRecorder
	left int
}

func (w *brokenWriter) Write(p []byte) (int, error) {
	if w.left--; w.left < 0 {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseRecorder.Write(p)
}
