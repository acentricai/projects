package store

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
)

// together runs writes that all wait at the same moment, in this order, and
// returns their errors.
func together(t *testing.T, d *DB, fns ...func(*Tx) error) []error {
	t.Helper()
	release := make(chan struct{})
	errs := make([]error, len(fns))
	var wg sync.WaitGroup
	wg.Go(func() { _ = d.Write(t.Context(), func(*Tx) error { <-release; return nil }) }) // In the same batch.
	synctest.Wait()
	for i, fn := range fns {
		wg.Go(func() {
			defer func() {
				if p := recover(); p != nil {
					errs[i] = errors.New("panic")
				}
			}()
			errs[i] = d.Write(t.Context(), fn)
		})
		synctest.Wait()
	}
	close(release)
	wg.Wait()
	return errs
}

// Writes that wait together share a commit. One that fails or panics takes only its
// own changes with it, and nobody is told or woken before the commit.
func TestSharedCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := open(t, privateDir(t), testSchema)
		failed := errors.New("failed")
		var woken []string
		wake := func(tx *Tx, text string) { tx.AfterCommit(func() { woken = append(woken, text) }) }
		errs := together(t, d,
			func(tx *Tx) error { wake(tx, "a"); return add("a")(tx) },
			func(tx *Tx) error { wake(tx, "b"); return errors.Join(add("b")(tx), failed) },
			func(tx *Tx) error { check(t, add("c")(tx)); panic("in a write") },
			func(tx *Tx) error {
				var n int
				check(t, tx.QueryRow(`SELECT count(*) FROM notes`).Scan(&n))
				if n != 1 || len(all(t, d)) != 0 || len(woken) != 0 {
					t.Error("not in one transaction", n, all(t, d), woken)
				}
				return add("d")(tx)
			},
		)
		if errs[0] != nil || !errors.Is(errs[1], failed) || errs[2] == nil || errs[3] != nil {
			t.Error(errs)
		}
		if got := all(t, d); !slices.Equal(got, []string{"a", "d"}) || !slices.Equal(woken, []string{"a"}) {
			t.Error(got, woken)
		}
	})
}

// SQLite can give up a whole transaction, for example when the disk is full. Then
// every write in it fails, and the next one works.
func TestLostBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := open(t, privateDir(t), testSchema)
		errs := together(t, d, add("a"), func(tx *Tx) error { _, err := tx.Exec(`ROLLBACK`); return err }, add("c"))
		if errs[0] == nil || errs[1] == nil || errs[2] != nil {
			t.Error(errs)
		}
		if got := all(t, d); !slices.Equal(got, []string{"c"}) {
			t.Error(got)
		}
	})
}

// The first write must not wait for others that have left the queue.
func TestCancelInBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := open(t, privateDir(t), testSchema)
		ctx, cancel := context.WithCancel(t.Context())
		release := make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() { check(t, d.Write(t.Context(), func(tx *Tx) error { <-release; return add("a")(tx) })) })
		synctest.Wait()
		for range 20 {
			wg.Go(func() {
				if err := d.Write(ctx, add("b")); err != nil && !errors.Is(err, context.Canceled) {
					t.Error(err)
				}
			})
		}
		synctest.Wait()
		close(release)
		cancel()
		wg.Wait()
		if got := all(t, d); got[0] != "a" {
			t.Error(got)
		}
	})
}

// Everything that Write reported as saved is there, whatever happens at once.
func TestManyWriters(t *testing.T) {
	d := open(t, privateDir(t), testSchema)
	failed := errors.New("failed")
	var wg sync.WaitGroup
	for w := range 16 {
		wg.Go(func() {
			for i := range 25 {
				text := string(rune('a'+w)) + string(rune('a'+i))
				bad := (w+i)%5 == 0
				err := d.Write(t.Context(), func(tx *Tx) error {
					if err := add(text)(tx); err != nil || !bad {
						return err
					}
					return failed
				})
				if bad != errors.Is(err, failed) || !bad && err != nil {
					t.Error(text, err)
				}
				if slices.Contains(all(t, d), text) == bad {
					t.Error("wrong after the write", text)
				}
			}
		})
	}
	wg.Wait()
	if got := len(all(t, d)); got != 16*25*4/5 {
		t.Error(got)
	}
}
