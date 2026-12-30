// Package looptest tests the loop against the real provider programs. Their
// tests supply local model endpoints, not accounts or subscriptions.
package looptest

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// Fixture starts a local model that requests one or two lookups, then answers.
type Fixture func(t *testing.T, two, steer bool) func(context.Context, provider.Profile) (provider.Provider, error)

// Adoption kills a Core after the final event, just before the provider
// publishes its commit. Another Core must adopt without running another tool
// or changing the live transcript, whatever the order on the provider's disk.
func Adoption(t *testing.T, kind, model string, fixture Fixture, stopAt func(string)) {
	for _, c := range []struct {
		name          string
		calls, steers int
	}{{"one", 1, 0}, {"two", 2, 0}, {"steer", 2, 1}} {
		t.Run(c.name, func(t *testing.T) {
			open := fixture(t, c.calls == 2, c.steers > 0)
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()
			dir := os.Getenv("LOOP_ADOPTION_CHILD")
			child := dir != ""
			if !child {
				dir = crash(t, ctx)

			}
			db, err := store.Open(ctx, dir, events.Schema, accounts.Schema, team.Schema, loop.Schema)
			check(t, err)
			defer db.Close()
			tools := &lookup{db: db, reverse: c.calls == 2 && kind == "codex", second: make(chan struct{}), steer: c.steers > 0, stopAt: stopAt}
			if !child {
				tools.stopAt = func(string) { t.Error("model called during recovery") }
			}
			factory := func(ctx context.Context, p provider.Profile) (provider.Provider, error) {
				adapter, err := open(ctx, p)
				if err != nil {
					return nil, err
				}
				return &local{Provider: adapter, account: provider.Account{ID: p.AccountID, Provider: kind}, tools: tools}, nil
			}
			log := events.New()
			ac := accounts.New(db, log, map[string]accounts.Factory{kind: factory})
			defer ac.Close()
			a, err := ac.Register(ctx, kind, kind, filepath.Join(dir, "profile"))
			check(t, err)
			tools.service, err = loop.New(ctx, db, log, ac)
			check(t, err)
			if child {
				check(t, db.Write(ctx, func(tx *store.Tx) error {
					who, err := team.New(log).CreateProject(tx, team.NewProject{Name: "Test", Grants: accounts.Grants{a.ID: {model: {}}}, Manager: team.NewMember{
						Machine: id.New[id.Machine](), Instructions: "Follow the application instructions.", Choice: accounts.Choice{Account: a.ID, Model: model, Reasoning: "medium"},
					}})
					if err != nil {
						return err
					}
					return tools.service.Enqueue(tx, who.Agent, loop.Input{Key: "question", Kind: loop.KindSystem, Delivery: team.Direct, Text: "Look up the label."})
				}))
				t.Fatal("missed commit", tools.service.Run(ctx, tools))
			}
			tools.verify(t, ctx, c.calls, c.steers)
		})
	}
}

func crash(t *testing.T, ctx context.Context) string {
	t.Helper()
	dir := t.TempDir()
	check(t, os.Chmod(dir, 0700))
	check(t, os.Mkdir(filepath.Join(dir, "profile"), 0700))
	exe, err := os.Executable()
	check(t, err)
	cmd := exec.CommandContext(ctx, exe, "-test.run=^"+t.Name()+"$", "-test.timeout=30s")
	cmd.Env = append(os.Environ(), "LOOP_ADOPTION_CHILD="+dir)
	out, err := cmd.CombinedOutput()
	if err == nil || ctx.Err() != nil || cmd.ProcessState == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("did not stop at publication: %v %s", err, out)
	}
	return dir
}

func (l *lookup) verify(t *testing.T, parent context.Context, wantCalls, wantSteers int) {
	t.Helper()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	read := func() ([]loop.Entry, loop.Status) {
		var entries []loop.Entry
		var status loop.Status
		check(t, l.db.Read(ctx, func(tx *store.Tx) error {
			list, err := team.Projects(tx)
			if err != nil {
				return err
			}
			if len(list) != 1 {
				return errors.New("lost the test project")
			}
			agent := list[0].Agent
			all, err := l.service.Status(tx, []id.Agent{agent})
			if err != nil {
				return err
			}
			status = all[agent]
			entries, err = l.service.Transcript(tx, agent, loop.Window{}, 30)
			return err
		}))
		if len(entries) == 0 {
			t.Fatal("no transcript to recover")
		}
		return entries, status
	}
	before, _ := read()
	var calls, steers int
	for _, e := range before {
		switch e.Event.Kind() {
		case provider.KindToolCall:
			calls++
		case provider.KindSteerMessage:
			steers++
		}
	}
	if calls != wantCalls || steers != wantSteers {
		t.Fatalf("got %d calls and %d steers", calls, steers)
	}
	if before[len(before)-1].Event.Item != (provider.AssistantMessage{Text: "answer"}) {
		t.Fatal("final answer was not saved before crash")
	}
	done := make(chan error, 1)
	go func() { done <- l.service.Run(ctx, l) }()
	defer func() { cancel(); check(t, <-done) }()
	for {
		after, st := read()
		if st.Stuck || after[0].Outcome == "rolled_back" {
			t.Fatalf("did not adopt: %s %+v", after[0].Outcome, st)
		}
		if after[0].Outcome == "adopted" && st.Problem == "" {
			if len(before) != len(after) {
				t.Fatalf("%d entries became %d", len(before), len(after))
			}
			for i, e := range after {
				if !reflect.DeepEqual(e.Event, before[i].Event) {
					t.Fatalf("event %d changed", i)
				}
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type local struct {
	provider.Provider
	account provider.Account
	tools   *lookup
}

func (p *local) Account(context.Context) (provider.Account, error) { return p.account, nil }

func (p *local) CreateSession(ctx context.Context, c provider.SessionConfig) (provider.Session, error) {
	s, err := p.Provider.CreateSession(ctx, c)
	if err != nil {
		return nil, err
	}
	return observed{s, p.tools}, nil
}

type observed struct {
	provider.Session
	tools *lookup
}

func (s observed) Run(ctx context.Context, r provider.RunRequest, h provider.Handlers) (provider.Result, error) {
	save := h.OnEvent
	h.OnEvent = func(ctx context.Context, e provider.Event) error {
		if err := save(ctx, e); err != nil {
			return err
		}
		switch v := e.Item.(type) {
		case provider.ToolCall:
			if s.tools.first == "" {
				s.tools.first = v.ID
			}
		case provider.ToolFinished:
			if v.CallID != s.tools.first {
				close(s.tools.second)
			}
		case provider.AssistantMessage:
			if v.Text == "answer" {
				s.tools.stopAt("provider/checkpoint/before-publish")
			}
		}
		return nil
	}
	return s.Session.Run(ctx, r, h)
}

type lookup struct {
	service        *loop.Service
	db             *store.DB
	first          string
	second         chan struct{}
	steer, reverse bool
	stopAt         func(string)
}

func (l *lookup) Definitions(team.Subject) []provider.Tool {
	return []provider.Tool{{Name: "lookup", Description: "Look up a label", InputSchema: []byte(`{"type":"object","properties":{"key":{}},"required":["key"],"additionalProperties":false}`)}}
}

func (l *lookup) Call(ctx context.Context, at loop.Attempt, c provider.ToolCall, release <-chan struct{}) (provider.ToolResult, error) {
	if c.ID == l.first {
		if l.steer {
			err := l.db.Write(ctx, func(tx *store.Tx) error {
				return l.service.Enqueue(tx, at.Agent, loop.Input{Key: "edit", Kind: loop.KindSystem, Delivery: team.Direct, Text: "revise the answer"})
			})
			if err != nil {
				return provider.ToolResult{}, err
			}
			select {
			case <-release:
			case <-ctx.Done():
				return provider.ToolResult{}, ctx.Err()
			}
		}
		// Codex accepts concurrent calls. Make the second result durable first.
		if l.reverse {
			select {
			case <-l.second:
			case <-ctx.Done():
				return provider.ToolResult{}, ctx.Err()
			}
		}
	}
	return provider.ToolResult{Text: "label-" + c.ID}, nil
}

func (*lookup) Evidence(context.Context, loop.Attempt, provider.ToolCall) (loop.Evidence, error) {
	return "", errors.New("unexpected evidence lookup")
}

func (*lookup) SaveTranscript(context.Context, team.Subject, func(io.Writer) error) error { return nil }
