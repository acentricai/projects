package loop

import (
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func TestBashPreviews(t *testing.T) {
	w := newWorld(t, nil)
	a, b := w.member(), w.member()

	w.send(a, "start", team.Direct)
	turn, _, err := w.begin(a, id.New[id.Run]())
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range []provider.ToolCall{
		{ID: "first", Name: "bash", Arguments: []byte(`{"command":"pwd"}`)},
		{ID: "second", Name: "bash", Arguments: []byte(`{"command":"` + strings.Repeat("α", 241) + `","cwd":"/ignored"}`)},
		{ID: "other", Name: "different", Arguments: []byte(`{"command":"other"}`)},
	} {
		if err := w.record(turn, uint64(i+1), c, batch{}); err != nil {
			t.Fatal(err)
		}
	}
	w.read(func(tx *store.Tx) error {
		return BashPreviews(tx, b.Agent, func(id.Run, string, string) bool { t.Error("read another agent's command"); return false })
	})
	for _, limit := range []int{1, 2} {
		count := 0
		w.read(func(tx *store.Tx) error {
			return BashPreviews(tx, a.Agent, func(run id.Run, call, text string) bool {
				count++
				if run != turn.run {
					t.Error("wrong run", run)
				}
				if count == 1 && (call != "second" || text != strings.Repeat("α", 240)) || count == 2 && (call != "first" || text != "pwd") {
					t.Errorf("unexpected preview %q %q", call, text)
				}
				return limit != 1
			})
		})
		if count != limit {
			t.Fatalf("got %d calls, want %d", count, limit)
		}
	}
}
