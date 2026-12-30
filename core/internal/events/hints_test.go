package events

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestHints(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := New()
		l.Hint(Member, "a") // Nobody listens yet.
		h, other := l.Hints(), l.Hints()
		defer h.Close()
		start := time.Now()
		next := func(after time.Duration, ids ...string) {
			t.Helper()
			<-h.New
			got := map[string]bool{}
			for _, c := range h.Take() {
				if c.Kind != Member || c.Number != 0 {
					t.Error("another change", c)
				}
				got[c.ID] = true
			}
			if at := time.Since(start); at != after || len(got) != len(ids) {
				t.Fatalf("got %v after %v, want %v after %v", got, at, ids, after)
			}
			for _, id := range ids {
				if !got[id] {
					t.Fatalf("got %v, want %v", got, ids)
				}
			}
		}
		l.Hint(Member, "a")
		next(0, "a")
		for range 10 { // The last of many is not lost, and does not wait for another one.
			time.Sleep(50 * time.Millisecond)
			l.Hint(Member, "a")
		}
		l.Hint(Member, "b") // Another object does not wait.
		next(500*time.Millisecond, "b")
		next(time.Second, "a")
		time.Sleep(500 * time.Millisecond)
		l.Hint(Member, "a") // The pause begins again.
		next(2*time.Second, "a")
		time.Sleep(time.Minute)
		l.hints.mu.Lock()
		left := len(l.hints.recent)
		l.hints.mu.Unlock()
		if len(h.New) != 0 || left != 0 {
			t.Fatal("something is left of hints that were taken")
		}
		l.Hint(Member, "a")
		next(62*time.Second, "a")
		// A stream that reads nothing holds nobody up, and gets each object once.
		if len(other.New) != 1 || len(other.Take()) != 2 {
			t.Fatal("the other stream misses something")
		}
		other.Close()
		l.HintMember("pr-1", "c")
		<-h.New
		got := h.Take()
		if len(got) != 1 || got[0] != (Change{Kind: Member, ID: "c", Project: "pr-1"}) {
			t.Fatalf("got %+v", got)
		}
		if len(other.Take()) != 0 {
			t.Fatal("a closed stream still collects hints")
		}
		time.Sleep(2 * time.Second)
	})
}
