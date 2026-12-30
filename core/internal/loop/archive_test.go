package loop

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func (w *world) archived(a team.Subject, files *cabinet, parts ...string) string {
	w.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		text, _ := files.read(a)
		if text == "" {
			continue
		}
		missing := false
		for _, part := range parts {
			missing = missing || !strings.Contains(text, part)
		}
		if !missing {
			return text
		}
	}
	text, _ := files.read(a)
	w.t.Fatal("the archive is not complete", text)
	return ""
}

func (w *world) export(a team.Subject, x Window, last int, f Format) string {
	w.t.Helper()
	var b bytes.Buffer
	check(w.t, w.loop.Export(w.t.Context(), a.Agent, x, last, f, &b))
	return b.String()
}

// Only a completed summary marks the transcript and writes the archive, and only
// when its turn commits. The archive ends where the summary began.
func TestCompaction(t *testing.T) {
	w := newWorld(t, nil)
	files := filed(w)
	a := w.member()
	w.start()
	x := w.ask(a, "one")
	x.Compact(provider.CompactionSkipped)
	w.finish(a, x, "first answer")
	x = w.ask(a, "two")
	x.Compact(provider.CompactionCompleted)
	w.pause(a) // The summary is lost with the turn.
	w.wait(a, "stopped", func(st Status) bool { return st.Phase == "" })
	w.resume(a)
	x = receive(t, w.turns)
	if text, _ := files.read(a); text != "" {
		t.Fatal("wrote an archive without a committed summary", text)
	}
	x.Compact(provider.CompactionCompleted)
	x.Compact(provider.CompactionCompleted) // Nothing was said since.
	x.Say("middle")
	x.Compact(provider.CompactionCompleted)
	w.finish(a, x, "after")

	text := w.archived(a, files, "first answer", "middle")
	contains(t, "the archive", text, false, "after", "rolled_back")
	if n := strings.Count(text, "**Compaction**"); n != 2 || !strings.HasSuffix(text, "middle\n\n---\n\n**Compaction**\n\n") {
		t.Fatal(n, text)
	}
	var marks []string
	for _, e := range w.transcript(a) {
		if e.Compaction {
			marks = append(marks, e.Outcome+" "+string(e.Event.Kind()))
		}
	}
	equal(t, "marks", marks, "committed user_message", "committed assistant_message")

	_, before := files.read(a)
	w.finish(a, w.ask(a, "three"), "ordinary")
	if _, saves := files.read(a); saves != before {
		t.Fatal("an ordinary turn wrote the archive")
	}
	if whole := w.export(a, Window{}, 0, Markdown); !strings.Contains(whole, "rolled_back") || strings.Count(whole, "**Compaction**") != 2 {
		t.Fatal(whole)
	}
}

// An archive that could not be written stays due, also when Core starts again. It
// holds up no turn.
func TestArchiveRetry(t *testing.T) {
	w := newWorld(t, nil)
	files := filed(w)
	files.err = problem.Offline
	a := w.member()
	w.start()
	x := w.ask(a, "one")
	x.Compact(provider.CompactionCompleted)
	w.finish(a, x, "first answer")
	w.finish(a, w.ask(a, "two"), "second answer")
	files.change(func() { files.err = nil })
	w.restart()
	contains(t, "the archive", w.archived(a, files, "input one"), false, "first answer")

	// The file is there, but Core stops before it knows.
	x = w.ask(a, "three")
	x.Compact(provider.CompactionCompleted)
	reached, release := faulttest.Block(t, "loop/archive/after-save")
	x.Finish("third answer")
	receive(t, reached)
	_, saves := files.read(a)
	w.crash(release)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, now := files.read(a); now == saves+1 {
			break
		} else if time.Now().After(deadline) {
			t.Fatal("not written again")
		}
	}
	w.settled(a)
	w.archived(a, files, "input one", "second answer", "input three")
}

// stuck has one Machine that does not answer. All others work.
type stuck struct {
	*cabinet
	agent id.Agent
	begun chan struct{}
}

func (s *stuck) SaveTranscript(ctx context.Context, who team.Subject, write func(io.Writer) error) error {
	if who.Agent == s.agent {
		s.begun <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	return s.cabinet.SaveTranscript(ctx, who, write)
}

// A Machine that does not answer holds up only its own archive. More work for that
// agent starts no second writer, and Core can stop meanwhile.
func TestArchiveOffline(t *testing.T) {
	w := newWorld(t, nil)
	files := filed(w)
	a, b := w.member(), w.member()
	s := &stuck{files, a.Agent, make(chan struct{}, 10)}
	w.tools = s
	w.start()
	compact := func(who team.Subject, key string) {
		x := w.ask(who, key)
		x.Compact(provider.CompactionCompleted)
		w.finish(who, x, "answer "+key)
	}
	compact(a, "one")
	receive(t, s.begun)
	compact(b, "two")
	w.archived(b, files, "input two")
	compact(a, "three")
	compact(b, "four")
	w.archived(b, files, "input two", "input four")
	quiet(t, "a second writer", s.begun)
	w.restart() // Waits for the writer.
	receive(t, s.begun)
}

// slow is a Machine that takes a file only when the test lets it.
type slow struct {
	Tools
	begun chan io.Writer
	ready chan struct{}
}

func (s slow) SaveTranscript(ctx context.Context, _ team.Subject, write func(io.Writer) error) error {
	s.begun <- io.Discard
	select {
	case <-s.ready:
		return write(io.Discard)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// One agent has one writer. While it writes, or somebody reads a transcript, the
// member and its project cannot be removed.
func TestArchiveWriters(t *testing.T) {
	w := newWorld(t, nil)
	s := slow{w.tools, make(chan io.Writer, 10), make(chan struct{})}
	w.tools = s
	a, other := w.member(), w.member()
	w.start()
	x := w.ask(a, "one")
	x.Compact(provider.CompactionCompleted)
	w.finish(a, x, "first answer")
	receive(t, s.begun)
	removable := func(member id.Member) error {
		return w.db.Write(t.Context(), func(tx *store.Tx) error { return w.loop.CheckExports(tx, a.Project, member) })
	}
	want(t, removable(a.Member), problem.Conflict)
	want(t, removable(""), problem.Conflict)
	check(t, removable(other.Member))
	w.move(a, w.second)
	w.send(a, "two", team.Direct)
	quiet(t, "two writers at once", s.begun)
	s.ready <- struct{}{}
	receive(t, s.begun)
	s.ready <- struct{}{}
	w.finish(a, receive(t, w.turns), "second answer")
	check(t, removable(""))

	reading, resume := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- w.loop.Export(t.Context(), a.Agent, Window{}, 0, Markdown, writer(func(p []byte) (int, error) {
			select {
			case <-resume:
			default:
				close(reading)
				<-resume
			}
			return len(p), nil
		}))
	}()
	receive(t, reading)
	want(t, removable(a.Member), problem.Conflict)
	close(resume)
	check(t, receive(t, done))
	check(t, removable(a.Member))
	want(t, w.loop.Export(t.Context(), "ag-none", Window{}, 0, Markdown, io.Discard), problem.NotFound)
	check(t, removable(""))
}

type writer func([]byte) (int, error)

func (w writer) Write(p []byte) (int, error) { return w(p) }

// Last counts the entries of this agent, not positions, which all agents share.
// What arrives during an export is not in it.
func TestExport(t *testing.T) {
	w := newWorld(t, nil)
	a, b := w.member(), w.member()
	w.start()
	for i := range 40 {
		w.finish(a, w.ask(a, "a"+string(rune('A'+i))), "answer")
		w.finish(b, w.ask(b, "b"+string(rune('A'+i))), "secret of another member")
	}
	log := w.transcript(a)
	if len(log) != 80 {
		t.Fatal(len(log))
	}
	lines := strings.SplitAfter(w.export(a, Window{}, 0, JSONL), "\n")
	if len(lines) != 81 || lines[80] != "" {
		t.Fatal(len(lines))
	}
	all := strings.Join(lines, "")
	contains(t, "the export", all, false, "another member")
	for i, line := range lines[:80] {
		var e struct{ Position int64 }
		check(t, json.Unmarshal([]byte(line), &e))
		if e.Position != log[i].Position {
			t.Fatal(i, line)
		}
	}
	for _, x := range []struct {
		window Window
		last   int
		want   []string
	}{
		{Window{}, 1, lines[79:]},
		{Window{}, 50, lines[30:]},
		{Window{}, 1000, lines},
		{Window{After: log[9].Position}, 0, lines[10:]},
		{Window{After: log[77].Position}, 5, lines[78:]},
		{Window{After: log[1].Position, Through: log[5].Position}, 2, lines[4:6]},
		{Window{After: log[79].Position}, 1, nil},
		{Window{After: 1 << 40, Through: 1 << 41}, 0, nil},
	} {
		if got := w.export(a, x.window, x.last, JSONL); got != strings.Join(x.want, "") {
			t.Fatal(x.window, x.last, got)
		}
	}
	wrote := false
	check(t, w.loop.Export(t.Context(), a.Agent, Window{}, 0, Markdown, writer(func(p []byte) (int, error) {
		if !wrote {
			wrote = true
			w.finish(a, w.ask(a, "late"), "late answer")
		}
		if bytes.Contains(p, []byte("late")) {
			t.Error("the export did not end where it began")
		}
		return len(p), nil
	})))
	broken := writer(func([]byte) (int, error) { return 0, io.ErrClosedPipe })
	want(t, w.loop.Export(t.Context(), a.Agent, Window{}, 0, JSONL, broken), io.ErrClosedPipe)
	want(t, w.loop.Export(t.Context(), a.Agent, Window{}, 0, "raw", io.Discard), problem.Invalid)
}

func TestMarkdown(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	image := provider.DigestImages([]provider.Image{{MIMEType: "image/png", Data: []byte("image")}})
	e := Entry{Position: 7, At: at, Provider: "claude", Outcome: "committed"}
	e.Choice.Model = "model"
	for _, x := range []struct {
		item    provider.Item
		outcome string
		origins []Origin
		want    string
	}{
		{provider.UserMessage{Text: "hello", ImageDigest: image}, "committed", []Origin{{Kind: KindMessage, From: "human"}}, "## Input · message · human · 2026-01-02T03:04:05.000000006Z · claude/model · #7\n\nhello\n\nImage digest · " + string(image) + "\n\n"},
		{provider.SteerMessage{MessageID: "m", Text: "wait"}, "rolled_back", make([]Origin, 2), "## Steer · 2 inputs · rolled_back · 2026"},
		{said("done"), "adopted", nil, "## Assistant · 2026"},
		{provider.ToolCall{ID: "t", Name: "bash", Arguments: json.RawMessage(`{}`)}, "uncertain", nil, "## Tool call · bash · t · uncertain · 2026"},
		{provider.ToolFinished{CallID: "t", Result: provider.ToolResult{Text: "a ```` fence", IsError: true}}, "committed", nil, "## Tool result · t · error · 2026-01-02T03:04:05.000000006Z · claude/model · #7\n\n`````\na ```` fence\n`````\n\n"},
	} {
		e.Event.Item, e.Outcome, e.Origins = x.item, x.outcome, x.origins
		if got := e.markdown(); !strings.HasPrefix(got, x.want) {
			t.Errorf("got  %q\nwant %q", got, x.want)
		}
	}
}
