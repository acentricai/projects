package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// How the first turn of each agent ends if Core does not stop before.
const (
	commits   = "commits"
	cancelled = "is cancelled"
	unsaved   = "completes, but the answer is lost"
	early     = "commits without the second input" // Which is just being steered.
)

// crashes lists where Core stops. Late means that the point only counts when the
// turn is about to end.
var crashes = []struct {
	point, turn string
	late        bool
}{
	{"loop/prepare/after-create", commits, false},
	{"loop/begin/after-save", commits, false},
	{"loop/event/before-save", commits, false},
	{"loop/event/before-save", commits, true},
	{"loop/event/after-save", commits, false},
	{"loop/event/after-save", commits, true},
	{"loop/tool/before-call", commits, false},
	{"loop/tool/after-call", commits, false},
	{"loop/steer/after-save", commits, false},
	{"loop/steer/after-send", commits, false},
	{"loop/steer/after-save", early, false},
	{"loop/steer/after-send", early, false},
	{"loop/run/returned", commits, false},
	{"loop/settle/after-status", commits, false},
	{"loop/settle/after-commit", commits, false},
	{"loop/run/returned", cancelled, true},
	{"loop/settle/after-uncertain", cancelled, true},
	{"loop/undo/after-intent", cancelled, true},
	{"loop/undo/after-provider", cancelled, true},
	{"loop/undo/after-save", cancelled, true},
	{"loop/adopt/after-save", unsaved, true},
	{"loop/adopt/after-provider", unsaved, true},
	{"store/write/before-commit", commits, true},
	{"store/write/after-commit", commits, true},
	{"store/write/before-commit", cancelled, true},
	{"store/write/after-commit", unsaved, true},
}

func TestCrashPointsAreCovered(t *testing.T) {
	files, err := filepath.Glob("*.go")
	check(t, err)
	for _, file := range files {
		text, err := os.ReadFile(file)
		check(t, err)
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		for _, m := range regexp.MustCompile(`fault\.Point\("([^"]+)"\)`).FindAllStringSubmatch(string(text), -1) {
			if !slices.ContainsFunc(crashes, func(c struct {
				point, turn string
				late        bool
			}) bool {
				return c.point == m[1]
			}) && !slices.Contains(transferPoints, m[1]) && !slices.Contains(abandonPoints, m[1]) {
				t.Errorf("no test stops at %s", m[1])
			}
		}
	}
}

// Core stops at every named point of a turn, with one agent and with twenty. After
// the restart every agent finishes: nothing it was told is lost or repeated, and
// what its tool did happens once.
func TestCrash(t *testing.T) {
	for _, agents := range []int{1, 20} {
		for _, c := range crashes {
			when := ""
			if c.late {
				when = " late"
			}
			t.Run(fmt.Sprintf("%d/%s%s/%s", agents, c.point, when, c.turn), func(t *testing.T) {
				crash(t, agents, c.point, c.turn, c.late)
			})
		}
	}
}

func crash(t *testing.T, agents int, point, ending string, late bool) {
	p := &player{ending: ending, hurry: make(chan struct{}), finished: make(chan struct{}, agents)}
	var reached <-chan struct{}
	var release func()
	arm := sync.OnceFunc(func() { reached, release = faulttest.Block(t, point) })
	armed := make(chan struct{})
	p.late = sync.OnceFunc(func() { arm(); close(armed) })
	w := newWorld(t, p.play)
	p.w = w
	w.tools = p
	var all []team.Subject
	for range agents {
		all = append(all, w.member())
		w.send(all[len(all)-1], "one", team.Direct)
	}
	if !late {
		p.late()
	}
	w.start()
	receive(t, armed)
	receive(t, reached)
	if ending == early {
		close(p.hurry)
		for range agents {
			receive(t, p.finished)
		}
	}
	// The process is cut off before the point lets it go on.
	w.dead.Store(true)
	killed := make(chan struct{})
	old := w.process
	go func() { defer close(killed); old.kill() }()
	if strings.HasPrefix(point, "store/") {
		release() // The database cannot close in the middle of a write.
	} else {
		<-old.closed()
		release()
	}
	receive(t, killed)
	w.open()
	w.start()
	for _, a := range all {
		w.settled(a)
		p.verify(a)
		if agents == 1 && strings.HasPrefix(point, "loop/adopt/") && w.transcript(a)[0].Outcome != "adopted" {
			t.Fatal("the completed parallel calls should have been adopted")
		}
	}
}

// closed closes when the database takes nothing more.
func (p *process) closed() <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for p.db.Read(context.Background(), func(*store.Tx) error { return nil }) == nil {
		}
	}()
	return done
}

// player is a model that does what its prompt says, and its tools. It calls the
// tool "work" once and waits for the input that this tool sends to the agent. A
// careful model does not repeat what the prompt reports as done.
type player struct {
	w      *world
	ending string
	late   func()
	// Only of a turn that ends early: when it does, and that the provider has committed it.
	hurry, finished chan struct{}

	mu    sync.Mutex
	calls map[string]int   // By run and call.
	done  map[id.Agent]int // What the tool "work" did.
}

const (
	proof   = "the work is done"
	resumed = "The previous attempt was interrupted"
)

func (p *player) play(x *scripted.Turn) {
	text := x.Request.Input
	if strings.Contains(text, "input one") && !strings.Contains(text, proof) {
		calls := []provider.ToolCall{{ID: "work", Name: "work", Arguments: json.RawMessage(`{"command":"echo ok && echo done > out.txt"}`)}}
		if p.ending == unsaved {
			calls = append(calls, provider.ToolCall{ID: "check", Name: "check", Arguments: json.RawMessage(`{"path":"out.txt"}`)})
		}
		if x.Call(calls...) == nil {
			return
		}
	}
	if !strings.Contains(text, "input two") && p.ending == early {
		<-p.hurry
		x.Finish("the answer")
		p.finished <- struct{}{}
		return
	}
	if !strings.Contains(text, "input two") {
		select {
		case s := <-x.Steers:
			x.Record(s)
		case <-x.Done():
			return
		}
	}
	first := !strings.Contains(text, resumed)
	p.late()
	switch {
	case first && p.ending == cancelled:
		x.Call(provider.ToolCall{ID: "cancel", Name: "cancel"})
	case first && p.ending == unsaved:
		x.Lose(provider.NativeRunCompleted, "the answer")
	default:
		x.Finish("the answer")
	}
}

func (*player) Definitions(team.Subject) []provider.Tool {
	schema := json.RawMessage(`{"type":"object"}`)
	return []provider.Tool{{Name: "work", InputSchema: schema}, {Name: "cancel", InputSchema: schema}, {Name: "check", InputSchema: schema}}
}

func (p *player) Call(ctx context.Context, at Attempt, c provider.ToolCall, _ <-chan struct{}) (provider.ToolResult, error) {
	p.mu.Lock()
	if p.calls == nil {
		p.calls, p.done = map[string]int{}, map[id.Agent]int{}
	}
	p.calls[string(at.Run)+"/"+c.ID]++
	p.mu.Unlock()
	if c.Name == "check" {
		return provider.ToolResult{Text: "checked"}, nil
	}
	// Both remaining tools call back into Core for the agent that waits for them.
	core := p.w.process
	switch c.Name {
	case "work":
		err := core.db.Write(ctx, func(tx *store.Tx) error {
			return core.loop.Enqueue(tx, at.Agent, message("two", team.Notice))
		})
		if err != nil {
			return provider.ToolResult{}, err
		}
		p.mu.Lock()
		p.done[at.Agent]++
		p.mu.Unlock()
		return provider.ToolResult{Text: proof}, nil
	case "cancel":
		if err := core.db.Write(ctx, func(tx *store.Tx) error { return core.loop.Interrupt(tx, []id.Run{at.Run}) }); err != nil {
			return provider.ToolResult{}, err
		}
		<-ctx.Done()
		return provider.ToolResult{}, ctx.Err()
	}
	return provider.ToolResult{}, errors.New("unknown tool")
}

func (*player) SaveTranscript(_ context.Context, _ team.Subject, write func(io.Writer) error) error {
	return write(io.Discard)
}

// Evidence finds the effect of the work, which is the input it has sent.
func (p *player) Evidence(ctx context.Context, at Attempt, c provider.ToolCall) (e Evidence, err error) {
	if c.Name != "work" {
		return "", nil
	}
	err = p.w.db.Read(ctx, func(tx *store.Tx) error {
		all, err := queryInputs(tx, `AND i.key='two'`, at.Agent)
		if len(all) > 0 {
			e = proof
		}
		return err
	})
	return e, err
}

func (p *player) verify(a team.Subject) {
	t := p.w.t
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if n := p.done[a.Agent]; n != 1 {
		t.Errorf("the work was done %d times", n)
	}
	for call, n := range p.calls {
		if n > 1 {
			t.Errorf("%s was called %d times", call, n)
		}
	}
	equal(t, "states", states(p.w.inputs(a)), Delivered, Delivered)
	seen := map[string]int{}
	answers := 0
	for _, e := range p.w.transcript(a) {
		switch e.Outcome {
		case "committed", "adopted":
			for _, o := range e.Origins {
				seen[o.Key]++
			}
			if e.Event.Sequence == e.Final {
				answers++
			}
		case "rolled_back":
		default:
			t.Errorf("a turn is still %s", e.Outcome)
		}
	}
	if len(seen) != 2 || seen["one"] != 1 || seen["two"] != 1 || answers == 0 {
		t.Errorf("the conversation has the inputs %v and %d answers", seen, answers)
	}
}
