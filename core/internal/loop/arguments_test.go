package loop

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/team"
)

func TestAdoptBashAfterLostCommit(t *testing.T) {
	w := newWorld(t, func(x *scripted.Turn) {
		x.Call(provider.ToolCall{ID: "work", Name: "bash", Arguments: json.RawMessage(`{"command":"echo ok && echo done > out.txt"}`)})
		x.Lose(provider.NativeRunCompleted, "finished")
	})
	a := w.member()
	w.start()
	w.send(a, "start", team.Direct)
	calls := w.tools.(gates)
	close(receive(t, calls).done)
	st := w.wait(a, "settled or stopped", func(st Status) bool {
		return st.Phase == "" && st.Waiting == "" && (st.Problem != "" || st.Inputs == 0 && st.Run == "")
	})
	log := w.transcript(a)
	if st.Problem != "" || len(calls) != 0 || len(log) != 4 || log[3].Outcome != "adopted" || log[3].Event.Item != said("finished") {
		t.Fatalf("after a lost commit: %+v, %d events, %d extra calls", st, len(log), len(calls))
	}
}

func TestReplayToolArguments(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.send(a, "start", team.Direct)
	x, _, err := w.begin(a, "turn")
	check(t, err)
	replay := func(c provider.ToolCall) error { return w.record(x, 1, c, batch{}) }
	call := provider.ToolCall{ID: "job", Name: "run", Arguments: json.RawMessage(`{"cmd":"cat < in", "args":[{"id":9007199254740993,"n":0.1234567890123456789},2]}`)}
	check(t, replay(call))
	const equivalent = ` { "args": [ {"n":0.1234567890123456789, "id":9007199254740993}, 2 ], "cmd": "cat \u003c in" } `
	copy := call
	copy.Arguments = json.RawMessage(equivalent)
	check(t, replay(copy))
	if !sameItem(call, copy) || string(copy.Arguments) != equivalent {
		t.Fatal("equivalent evidence must match without rewriting it")
	}
	for _, change := range []struct{ from, to string }{
		{"9007199254740993", "9007199254740992"},
		{"0.1234567890123456789", "0.1234567890123456788"},
		{`\u003c`, `\u003e`},
		{`"args":`, `"args":null, "args":`},
		{`}, 2`, `}, "2"`},
	} {
		copy.Arguments = json.RawMessage(strings.Replace(equivalent, change.from, change.to, 1))
		if sameItem(call, copy) {
			t.Fatalf("changed evidence accepted: %s", copy.Arguments)
		}
		want(t, replay(copy), ErrConflict)
	}
}
