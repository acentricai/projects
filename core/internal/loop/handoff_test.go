package loop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// cabinet keeps the archives that the agents write.
type cabinet struct {
	Tools
	mu    sync.Mutex
	files map[id.Agent]string
	saves int
	err   error
	more  []provider.Tool
}

func (c *cabinet) SaveTranscript(_ context.Context, who team.Subject, write func(io.Writer) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	var b strings.Builder
	if err := write(&b); err != nil {
		return err
	}
	if c.files == nil {
		c.files = map[id.Agent]string{}
	}
	c.files[who.Agent] = b.String()
	c.saves++
	return nil
}

func (c *cabinet) Definitions(who team.Subject) []provider.Tool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append(c.Tools.Definitions(who), c.more...)
}

func (c *cabinet) read(a team.Subject) (string, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.files[a.Agent], c.saves
}

func (c *cabinet) change(fn func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fn()
}

func filed(w *world) *cabinet {
	c := &cabinet{Tools: w.tools}
	w.tools = c
	return c
}

// move saves another account as the choice of an agent.
func (w *world) move(a team.Subject, to id.Account) {
	w.t.Helper()
	w.write(func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE members SET account=? WHERE id=?`, to, a.Member); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE agents SET revision=revision+1 WHERE member=?`, a.Member)
		return err
	})
}

// ask sends an input and returns the turn that answers it.
func (w *world) ask(a team.Subject, key string) *scripted.Turn {
	w.t.Helper()
	w.send(a, key, team.Direct)
	return receive(w.t, w.turns)
}

func (w *world) finish(a team.Subject, x *scripted.Turn, text string) {
	w.t.Helper()
	x.Finish(text)
	w.settled(a)
}

func contains(t *testing.T, what, text string, want bool, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if strings.Contains(text, part) != want {
			t.Fatalf("%s: %q is there: %v\n%s", what, part, !want, text)
		}
	}
}

// An account that is new to the conversation gets all of it. The first account gets
// its old session back and only what it missed. No tool runs again.
func TestSwitchAndReturn(t *testing.T) {
	w := newWorld(t, nil)
	files := filed(w)
	tools := files.Tools.(gates)
	a := w.member()
	w.start()
	x := w.ask(a, "one")
	go func() { x.Call(provider.ToolCall{ID: "tool", Name: "test"}); x.Finish("first answer") }()
	close(receive(t, tools).done)
	w.settled(a)
	if _, saves := files.read(a); saves != 0 {
		t.Fatal("an ordinary turn wrote the archive")
	}

	w.move(a, w.second)
	y := w.ask(a, "two")
	if y.Config.ID == x.Config.ID || y.Request.Handoff == nil {
		t.Fatal("no new session", y.Config.ID)
	}
	contains(t, "the new session", y.Request.Handoff.Preview(), true, "input one", "completed", "first answer")
	contains(t, "the history", y.Request.Handoff.Preview(), false, "input two")
	archive, saves := files.read(a)
	contains(t, "the archive", archive, true, "input one", "first answer")
	contains(t, "the archive", archive, false, "input two", "Compaction")
	if saves != 1 {
		t.Fatal(saves)
	}
	w.finish(a, y, "second answer")
	if z := w.ask(a, "three"); z.Config.ID != y.Config.ID || z.Request.Handoff != nil {
		t.Fatal("the next turn moved again")
	} else {
		w.finish(a, z, "third answer")
	}

	w.move(a, w.account)
	w.restart()
	z := w.ask(a, "four")
	if z.Config.ID != x.Config.ID || z.Request.Handoff == nil {
		t.Fatal("the first account did not get its session back")
	}
	contains(t, "what it missed", z.Request.Handoff.Preview(), true, "input two", "second answer", "input three", "third answer")
	contains(t, "what it missed", z.Request.Handoff.Preview(), false, "input one", "first answer")
	w.finish(a, z, "fourth answer")
	quiet(t, "a tool ran again", tools)
	equal(t, "states", states(w.inputs(a)), Delivered, Delivered, Delivered, Delivered)
}

// The turn that runs keeps its account to the end. A message that is sent together
// with the new choice goes to the next turn, which has the new one.
func TestSwitchDuringTurn(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	x := w.ask(a, "one")
	w.move(a, w.second)
	w.send(a, "two", team.Direct)
	quiet(t, "a message crossed accounts", x.Steers)
	x.Finish("first answer")
	y := receive(t, w.turns)
	contains(t, "the new session", y.Request.Handoff.Preview(), true, "input one", "first answer")
	contains(t, "the prompt", y.Request.Input, true, "input two")
	w.finish(a, y, "second answer")
	if log := w.transcript(a); log[0].Choice.Account != w.account || log[2].Choice.Account != w.second {
		t.Fatal(log)
	}
}

// A turn that was rolled back is not part of the history. The first turn with the
// new account can fail too, and then the move is made again.
func TestSwitchAfterRollback(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	x := w.ask(a, "one")
	w.finish(a, x, "first answer")
	y := w.ask(a, "two")
	y.Say("never happened")
	w.pause(a)
	w.wait(a, "stopped", func(st Status) bool { return st.Phase == "" })
	w.move(a, w.second)
	w.resume(a)
	z := receive(t, w.turns)
	contains(t, "the new session", z.Request.Handoff.Preview(), true, "first answer")
	contains(t, "the new session", z.Request.Handoff.Preview(), false, "never happened", "input two")
	contains(t, "the prompt", z.Request.Input, true, "input two", "interrupted")
	w.pause(a)
	w.wait(a, "stopped", func(st Status) bool { return st.Phase == "" })
	w.resume(a)
	z = receive(t, w.turns)
	contains(t, "the second attempt", z.Request.Handoff.Preview(), true, "first answer")
	w.finish(a, z, "second answer")
	w.move(a, w.account)
	if z = w.ask(a, "three"); z.Config.ID != x.Config.ID {
		t.Fatal("no return after a rollback")
	}
	w.finish(a, z, "third answer")
}

// Tools are part of a session. With other tools the conversation continues in a new
// one, also with the same account.
func TestSwitchTools(t *testing.T) {
	w := newWorld(t, nil)
	files := filed(w)
	a := w.member()
	w.start()
	x := w.ask(a, "one")
	w.finish(a, x, "first answer")
	files.change(func() { files.more = []provider.Tool{{Name: "new", InputSchema: json.RawMessage(`{"type":"object"}`)}} })
	y := w.ask(a, "two")
	if y.Config.ID == x.Config.ID || len(y.Config.Tools) != 2 {
		t.Fatal(y.Config)
	}
	contains(t, "the new session", y.Request.Handoff.Preview(), true, "input one", "first answer")
	w.finish(a, y, "second answer")
	// The same schema formatted differently must not force another handoff.
	files.change(func() { files.more[0].InputSchema = json.RawMessage(`{ "type": "obj\u0065ct" }`) })
	z := w.ask(a, "three")
	if z.Config.ID != y.Config.ID || z.Request.Handoff != nil {
		t.Fatal("switched sessions on a formatting change")
	}
	w.finish(a, z, "third answer")
}

// Nothing is sent before the history is safe. A Machine that is away is tried
// again. Anything else stops the agent until somebody has looked.
func TestSwitchWithoutArchive(t *testing.T) {
	w := newWorld(t, nil)
	files := filed(w)
	a := w.member()
	w.start()
	w.finish(a, w.ask(a, "one"), "first answer")
	w.move(a, w.second)
	files.change(func() { files.err = problem.Offline })
	w.send(a, "two", team.Direct)
	w.wait(a, "delayed", func(st Status) bool { return st.Waiting == Failure && st.Problem == "" })
	files.change(func() { files.err = problem.Denied })
	w.resume(a)
	w.stopped(a, ArchiveUnavailable)
	quiet(t, "sent without an archive", w.turns)
	files.change(func() { files.err = nil })
	w.send(a, "three", team.Direct)
	x := receive(t, w.turns)
	contains(t, "the prompt", x.Request.Input, true, "input two", "input three")
	w.finish(a, x, "second answer")
}

// What does not fit is left out in steps: first the tools, then all but the ends of
// the last exchange. The archive has everything.
func TestSwitchTooLarge(t *testing.T) {
	w := newWorld(t, nil)
	files := filed(w)
	tools := files.Tools.(gates)
	a := w.member()
	w.start()
	x := w.ask(a, "one")
	go func() {
		x.Call(provider.ToolCall{ID: "tool", Name: "test", Arguments: json.RawMessage(fmt.Sprintf(`{"x":%q}`, strings.Repeat("x", provider.DefaultHandoffBytes)))})
		x.Finish("first answer")
	}()
	close(receive(t, tools).done)
	w.settled(a)
	w.move(a, w.second)
	y := w.ask(a, "two")
	contains(t, "without tools", y.Request.Handoff.Preview(), true, "input one", "first answer")
	contains(t, "without tools", y.Request.Handoff.Preview(), false, "completed", "xxx")

	huge := "start-token" + strings.Repeat("界", 24000) + "end-token"
	w.finish(a, y, huge)
	w.move(a, w.account)
	z := w.ask(a, "three")
	if z.Config.ID == x.Config.ID || z.Config.ID == y.Config.ID {
		t.Fatal("a turn that does not fit was left out of an old session")
	}
	excerpt := z.Request.Handoff.Preview()
	contains(t, "the excerpt", excerpt, true, "input two", "end-token", "Truncated excerpts", string(a.Agent)+".md")
	contains(t, "the excerpt", excerpt, false, "start-token", "first answer", "\uFFFD")
	if n := strings.Count(excerpt, "界") * len("界"); n > excerptBytes || n < excerptBytes-100 {
		t.Fatal(n)
	}
	archive, _ := files.read(a)
	contains(t, "the archive", archive, true, huge, "xxx", "first answer")
	w.finish(a, z, "third answer")
}

func TestHistoricalImages(t *testing.T) {
	digest := provider.DigestImages([]provider.Image{{MIMEType: "image/png", Data: []byte("fixture")}})
	user := provider.UserMessage{Text: "request", ImageDigest: digest}
	steer := provider.SteerMessage{MessageID: "correction", Text: "update", ImageDigest: digest}
	tool := provider.ToolFinished{CallID: "call", Result: provider.ToolResult{Text: "result", IsError: true}, ImageDigest: digest}
	u := withoutImages(user).(provider.UserMessage)
	v := withoutImages(steer).(provider.SteerMessage)
	x := withoutImages(tool).(provider.ToolFinished)
	if u.ImageDigest != "" || v.ImageDigest != "" || x.ImageDigest != "" || v.MessageID != steer.MessageID || x.CallID != tool.CallID || !x.Result.IsError {
		t.Fatal(u, v, x)
	}
	for _, text := range []string{u.Text, v.Text, x.Result.Text} {
		contains(t, "the text", text, true, "image omitted")
	}
	if withoutImages(said("text")) != said("text") {
		t.Fatal("changed a message without an image")
	}
}

func TestNeedsNewSession(t *testing.T) {
	for _, err := range []error{provider.ErrSessionLost, ErrUnsettled, provider.ErrSessionBusy, provider.ErrInvalidHistory, context.Canceled} {
		if needsNewSession(err) {
			t.Error("a new session would hide", err)
		}
	}
	if !needsNewSession(fmt.Errorf("return: %w", provider.ErrHistoryDiverged)) {
		t.Error("a session that has diverged cannot be continued")
	}
}

var transferPoints = []string{"loop/transfer/after-archive", "loop/transfer/after-create", "loop/archive/after-save"}

// Core stops while a conversation moves. After the restart the move is made again,
// and the input is answered once.
func TestCrashDuringTransfer(t *testing.T) {
	for _, point := range transferPoints {
		t.Run(point, func(t *testing.T) {
			w := newWorld(t, nil)
			files := filed(w)
			a := w.member()
			w.start()
			w.finish(a, w.ask(a, "one"), "first answer")
			w.move(a, w.second)
			reached, release := faulttest.Block(t, point)
			w.send(a, "two", team.Direct)
			receive(t, reached)
			w.crash(release)
			x := receive(t, w.turns)
			contains(t, "the new session", x.Request.Handoff.Preview(), true, "input one", "first answer")
			w.finish(a, x, "second answer")
			quiet(t, "a second turn", w.turns)
			archive, _ := files.read(a)
			contains(t, "the archive", archive, true, "first answer")
			equal(t, "states", states(w.inputs(a)), Delivered, Delivered)
		})
	}
}

// crash cuts the process off before a blocked point goes on, and starts the next.
func (w *world) crash(release func()) {
	w.dead.Store(true)
	killed := make(chan struct{})
	old := w.process
	go func() { defer close(killed); old.kill() }()
	<-old.closed()
	release()
	receive(w.t, killed)
	w.open()
	w.start()
}

func TestReturnAfterImages(t *testing.T) {
	w := newWorld(t, nil)
	filed(w)
	a := w.member()
	w.start()
	var buf bytes.Buffer
	check(t, png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 1, 1))))
	ask := func(key string) *scripted.Turn {
		in := message(key, team.Direct)
		in.Images = []Image{{MIMEType: "image/png", Data: buf.Bytes()}}
		w.write(func(tx *store.Tx) error { return w.loop.Enqueue(tx, a.Agent, in) })
		return receive(t, w.turns)
	}
	x := ask("one")
	w.finish(a, x, "first")
	w.move(a, w.second)
	y := ask("two")
	w.finish(a, y, "second")
	h, _, err := w.loop.history(t.Context(), a.Agent, x.Config.ID)
	check(t, err)
	if h.Turns[0].Events[0].Item.(provider.UserMessage).ImageDigest == "" || h.Turns[1].Events[0].Item.(provider.UserMessage).ImageDigest != "" {
		t.Fatal("wrong image digests in return history")
	}
	w.move(a, w.account)
	z := w.ask(a, "three")
	if z.Config.ID != x.Config.ID || z.Request.Handoff == nil {
		t.Fatal("return discarded the original session")
	}
	contains(t, "missed turn", z.Request.Handoff.Preview(), true, "input two", "image omitted")
	contains(t, "native turn", z.Request.Handoff.Preview(), false, "input one")
	w.finish(a, z, "third")
}
