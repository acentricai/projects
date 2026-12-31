package api

import (
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acentricai/projects/internal/link"
)

// Nothing waits longer than for the write under way, although each write takes long.
func TestCollect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const write, pause = 490 * time.Millisecond, 30 * time.Millisecond
		from, to := make(chan typed), make(chan typed)
		go collect(t.Context(), from, to)
		size := func(n uint16) typed { return typed{size: link.TerminalSize{Cols: n, Rows: 1}} }
		var sent [60]time.Time
		go func() {
			defer close(from)
			for key := range byte(60) {
				sent[key] = time.Now()
				from <- typed{input: []byte{key}}
				if key == 40 {
					for n := range uint16(5) {
						from <- size(n + 1)
					}
				}
				time.Sleep(pause)
			}
		}()
		var got []byte
		sizes := 0
		for next := range to {
			for _, key := range next.input {
				if waited := time.Since(sent[key]); waited > 3*write {
					t.Errorf("key %d waited %s", key, waited)
				}
			}
			if next.input == nil {
				sizes++
				if next.size.Cols != 5 || len(got) != 41 {
					t.Error("size", next.size, "after", len(got))
				}
			}
			got = append(got, next.input...)
			time.Sleep(write)
		}
		if len(got) != 60 || !slices.IsSorted(got) || sizes != 1 {
			t.Error(got, sizes)
		}
	})
}

// Whoever sends faster than the Machine takes it has to wait.
func TestCollectLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		from, to := make(chan typed), make(chan typed)
		go collect(t.Context(), from, to)
		piece, sent := []byte(strings.Repeat("x", maxInput/4)), 0
		go func() {
			for range 20 {
				from <- typed{input: slices.Clone(piece)}
				sent++
			}
			close(from)
		}()
		synctest.Wait()
		if sent != 4 {
			t.Error("took", sent)
		}
		total := 0
		for next := range to {
			total += len(next.input)
		}
		if total != 20*len(piece) {
			t.Error(total)
		}
	})
}
