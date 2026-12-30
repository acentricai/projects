package loop

import (
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func TestRecent(t *testing.T) {
	w := newWorld(t, nil)
	a, b, other := w.member(), w.member(), w.member()
	var first turn
	for i, m := range []team.Subject{a, other, b} {
		w.send(m, "start", team.Direct)
		run, _, err := w.beginIn(string(m.Agent), m, id.New[id.Run]())
		check(t, err)
		check(t, w.record(run, 1, provider.AssistantMessage{Text: strings.Repeat("ä", 400)}, batch{}))
		if i == 0 {
			first = run
		}
	}
	for i, item := range []provider.Item{
		provider.ToolCall{ID: "1", Name: "bash", Arguments: []byte(`{"command":"pwd","cwd":"/private"}`)},
		provider.ToolFinished{CallID: "1", Result: provider.ToolResult{Text: "broken", IsError: true}},
		provider.ToolCall{ID: "2", Name: "send_message", Arguments: []byte(`{"to":"human","content":"hello"}`)},
		provider.ToolCall{ID: "3", Name: "else", Arguments: []byte(`{"other":"private"}`)},
	} {
		check(t, w.record(first, uint64(i+2), item, batch{}))
	}
	get := func(start *int64, kind provider.EventKind, limit int, agents ...id.Agent) (out []Glance) {
		t.Helper()
		w.read(func(tx *store.Tx) (err error) { out, err = Recent(tx, agents, start, kind, limit); return err })
		for i, g := range out {
			if i > 0 && g.Position <= out[i-1].Position || g.Outcome != "active" || g.At.IsZero() || strings.Contains(g.Text, "private") {
				t.Fatal(out)
			}
		}
		return out
	}
	all := get(nil, "", 100, a.Agent, b.Agent)
	if len(all) != 8 || all[0].Kind != provider.KindUserMessage || all[0].Agent != a.Agent || all[1].Text != strings.Repeat("ä", 240) || all[2].Agent != b.Agent {
		t.Fatal(all)
	}
	tail := all[4:]
	if tail[0].Text != "pwd" || tail[0].Tool != "bash" || tail[1].Text != "broken" || !tail[1].Failed || tail[0].Failed || tail[2].Text != "hello" || tail[3].Text != "" || tail[3].Tool != "else" {
		t.Fatal(tail)
	}
	same := func(what string, got, want []Glance) {
		t.Helper()
		if len(got) != len(want) || len(got) > 0 && (got[0] != want[0] || got[len(got)-1] != want[len(want)-1]) {
			t.Fatal(what, got)
		}
	}
	same("the latest", get(nil, "", 2, a.Agent, b.Agent), all[6:])
	same("the first", get(new(int64(0)), "", 2, a.Agent, b.Agent), all[:2])
	same("the next", get(&all[1].Position, "", 2, a.Agent, b.Agent), all[2:4])
	same("the end", get(&all[7].Position, "", 2, a.Agent, b.Agent), nil)
	same("one agent", get(nil, "", 100, b.Agent), all[2:4])
	same("one kind", get(nil, provider.KindToolFinished, 100, a.Agent, b.Agent), all[5:6])
	same("nobody", get(nil, "", 100), nil)
}
