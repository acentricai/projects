//go:build live

package loop

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/antigravity"
	"github.com/acentricai/projects/core/internal/provider/claude"
	"github.com/acentricai/projects/core/internal/provider/codex"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
)

// liveTurn is how long a real model may take for one turn.
const liveTurn = 3 * time.Minute

// liveKinds are the providers with the model that the test uses and the variable
// that names a signed-in profile. The profile must be a private directory that no
// Core uses. Its label is the one that the live tests of the adapter use.
var liveKinds = map[string]struct {
	home, label, model string
	open               accounts.Factory
}{
	"codex": {"CODEX_LIVE_HOME", "test", "gpt-6.3-astra", func(ctx context.Context, p provider.Profile) (provider.Provider, error) {
		return codex.New(ctx, codex.Options{Profile: p})
	}},
	"claude": {"CLAUDE_LIVE_HOME", "live", "claude-sonnet-5-6", func(ctx context.Context, p provider.Profile) (provider.Provider, error) {
		return claude.New(ctx, claude.Options{Profile: p})
	}},
	"antigravity": {"AGY_LIVE_HOME", "live", "gemini-4-neon", func(ctx context.Context, p provider.Profile) (provider.Provider, error) {
		return antigravity.New(ctx, antigravity.Options{Profile: p})
	}},
}

// labelled is a real provider that goes by the name that this Core has given it.
type labelled struct {
	provider.Provider
	name string
}

func (l labelled) Account(ctx context.Context) (provider.Account, error) {
	a, err := l.Provider.Account(ctx)
	a.ID = l.name
	return a, err
}

// liveWorld is a Core with one agent and a real account of every provider. It uses
// their allowance, with synthetic data only.
func liveWorld(t *testing.T, tools Tools) (w *world, a team.Subject, choices map[string]accounts.Choice) {
	t.Helper()
	homes := map[string]string{}
	for kind, v := range liveKinds {
		if homes[kind] = os.Getenv(v.home); homes[kind] == "" {
			t.Skipf("set %s to a signed-in profile, this uses its allowance", v.home)
		}
	}
	w = &world{t: t, dir: storetest.Dir(t), tools: tools, grants: accounts.Grants{}, runtimes: map[string]accounts.Factory{}}
	for kind, v := range liveKinds {
		w.runtimes[kind] = func(ctx context.Context, p provider.Profile) (provider.Provider, error) {
			name := p.AccountID
			p.AccountID = v.label
			real, err := v.open(ctx, p)
			if err != nil {
				return nil, err
			}
			return labelled{real, name}, nil
		}
	}
	w.open()
	choices = map[string]accounts.Choice{}
	for kind, home := range homes {
		x, err := w.accounts.Register(t.Context(), kind, kind, home)
		check(t, err)
		choices[kind] = accounts.Choice{Account: x.ID, Model: liveKinds[kind].model}
		w.grants[x.ID] = map[string]*accounts.ModelGrant{liveKinds[kind].model: {}}
	}
	w.account = choices["codex"].Account
	w.write(func(tx *store.Tx) (err error) {
		w.manager, err = w.team.CreateProject(tx, team.NewProject{Name: "Test", Grants: w.grants,
			Manager: team.NewMember{Machine: id.New[id.Machine](), Choice: choices["codex"]}})
		if err != nil {
			return err
		}
		a, err = w.team.CreateMember(tx, w.manager, team.NewMember{Name: "Member", Machine: id.New[id.Machine](), Choice: choices["codex"]})
		return err
	})
	w.start()
	return w, a, choices
}

// lookup is the only tool. It knows one label at a time and tells it once.
type lookup struct {
	mu         sync.Mutex
	key, label string
	calls      int
	called     func() // Before the label is told.
	archive    string
}

func (l *lookup) next(key, label string, called func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.key, l.label, l.calls, l.called = key, label, 0, called
}

func (l *lookup) state() (calls int, archive string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls, l.archive
}

func (l *lookup) Definitions(team.Subject) []provider.Tool {
	return []provider.Tool{{Name: "lookup", Description: "Look up the label of a key.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"key":{"type":"string"}},"required":["key"],"additionalProperties":false}`)}}
}

func (l *lookup) Call(_ context.Context, _ Attempt, c provider.ToolCall, _ <-chan struct{}) (provider.ToolResult, error) {
	l.mu.Lock()
	l.calls++
	calls, key, label, called := l.calls, l.key, l.label, l.called
	l.mu.Unlock()
	var args struct{ Key string }
	if err := json.Unmarshal(c.Arguments, &args); err != nil || c.Name != "lookup" || calls != 1 || args.Key != key {
		return provider.ToolResult{}, problem.Invalid
	}
	if called != nil {
		called()
	}
	return provider.ToolResult{Text: label}, nil
}

func (l *lookup) Evidence(context.Context, Attempt, provider.ToolCall) (Evidence, error) {
	return "", nil
}

func (l *lookup) SaveTranscript(_ context.Context, _ team.Subject, write func(io.Writer) error) error {
	var b strings.Builder
	if err := write(&b); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.archive = b.String()
	return nil
}

func (w *world) choose(a team.Subject, c accounts.Choice) {
	w.t.Helper()
	w.move(a, c.Account)
	w.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agents SET model=? WHERE id=?`, c.Model, a.Agent)
		return err
	})
}

// answer waits until all inputs have an answer. It returns the last one and the
// session that gave it.
func (w *world) answer(a team.Subject, total int) (text, session string) {
	w.t.Helper()
	for deadline := time.Now().Add(liveTurn); ; time.Sleep(50 * time.Millisecond) {
		st := w.status(a)
		if st.Problem != "" || st.Waiting != "" {
			w.t.Fatalf("the agent stopped: %+v", st)
		}
		if done := states(w.inputs(a)); st.Activity == Idle && st.Inputs == 0 && len(done) == total && !slices.ContainsFunc(done, func(s State) bool { return s != Delivered }) {
			break
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("no answer: %+v", st)
		}
	}
	all := w.transcript(a)
	last := all[len(all)-1]
	said, ok := last.Event.Item.(provider.AssistantMessage)
	if !ok {
		w.t.Fatalf("the turn ends with %T", last.Event.Item)
	}
	w.read(func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT session FROM turns WHERE agent=? ORDER BY number DESC LIMIT 1`, a.Agent).Scan(&session)
	})
	return said.Text, session
}

func (w *world) say(a team.Subject, key, text string) {
	w.t.Helper()
	w.write(func(tx *store.Tx) error {
		in := message(key, team.Direct)
		in.Text = text
		return w.loop.Enqueue(tx, a.Agent, in)
	})
}

// TestLiveSwitches moves one conversation across the three providers and back. Each
// turn has to know the labels of all earlier ones, which only their tool results had.
// The second round also sends a message during the turn. An account that had the
// conversation before gets its own session back.
func TestLiveSwitches(t *testing.T) {
	tools := &lookup{}
	w, a, choices := liveWorld(t, tools)
	names := map[string]string{"antigravity": "mcp_app_lookup"}
	sessions := map[string]string{}
	var labels []string
	inputs := 0
	for i, kind := range []string{"codex", "claude", "antigravity", "codex", "antigravity", "claude", "codex", "codex"} {
		label, key := "tag-"+rand.Text()[:8], fmt.Sprintf("k%d", i)
		name := names[kind]
		if name == "" {
			name = "lookup"
		}
		steer := i >= 3
		update := fmt.Sprintf("Update %d: no further tools. Reply with all labels so far in order, including the newest.", i)
		tools.next(key, label, func() {
			if steer {
				w.say(a, "update "+key, update)
			}
		})
		w.choose(a, choices[kind])
		before := len(w.transcript(a))
		w.say(a, "ask "+key, fmt.Sprintf("This is a memory test. Call the tool %s exactly once, with the key %s, and use no other tool. Never look up an old key. Then reply only with all labels that the tool has returned so far, in order and separated by spaces.", name, key))
		if inputs++; steer {
			inputs++
		}
		text, session := w.answer(a, inputs)
		turn := w.transcript(a)[before:]
		labels = append(labels, label)
		at := -1
		for _, v := range labels {
			next := strings.Index(text, v)
			if next <= at {
				t.Fatalf("turn %d with %s: a label is missing or in the wrong place", i, kind)
			}
			at = next
		}
		if calls, _ := tools.state(); calls != 1 {
			t.Fatalf("turn %d with %s: %d calls", i, kind, calls)
		}
		if turn[0].Choice.Account != choices[kind].Account {
			t.Fatalf("turn %d went to another account", i)
		}
		steers := 0
		for _, e := range turn {
			if _, ok := e.Event.Item.(provider.SteerMessage); ok {
				steers++
			}
		}
		if old := sessions[kind]; old != "" && old != session {
			t.Fatalf("turn %d with %s did not continue its own session", i, kind)
		}
		sessions[kind] = session
		t.Logf("turn %d with %s: %d labels, %d messages during the turn", i, kind, len(labels), steers)
	}
	_, archive := tools.state()
	contains(t, "the archive", archive, true, labels[:6]...)
	contains(t, "the archive", archive, false, labels[7])
}

// TestLiveCompaction lowers the limit at which Codex summarizes. What the summary
// may have dropped is in the archive, and the session goes on.
func TestLiveCompaction(t *testing.T) {
	tools := &lookup{}
	w, a, choices := liveWorld(t, tools)
	ask := func(n int, text string) (string, string) {
		w.say(a, fmt.Sprint(n), text)
		return w.answer(a, n)
	}
	word := "KESTREL" + rand.Text()[:6]
	_, session := ask(1, "The code word is "+word+". Use no tools. Reply only OK.")
	_, err := w.accounts.SetCompaction(t.Context(), choices["codex"].Account, 1, 6000)
	check(t, err)
	found := false
	for n := 2; n < 5 && !found; n++ {
		text, now := ask(n, "Ignore the padding below. Use no tools. Reply only with the code word.\n"+strings.Repeat(" pad", 7200))
		if !strings.Contains(text, word) || now != session {
			t.Fatal("the conversation was lost at turn", n)
		}
		found = slices.ContainsFunc(w.transcript(a), func(e Entry) bool { return e.Compaction })
	}
	if !found {
		t.Fatal("no compaction was reported")
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, archive := tools.state(); archive != "" {
			contains(t, "the archive", archive, true, word, "Compaction")
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no archive")
		}
	}
}
