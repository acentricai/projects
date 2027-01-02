package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/problem"
)

func notes(sql string) Schema {
	return Schema{Module: "notes", Files: fstest.MapFS{"schema/001.sql": {Data: []byte(sql)}}}
}

var testSchema = notes(`CREATE TABLE notes (id INTEGER PRIMARY KEY, text TEXT NOT NULL) STRICT`)

func open(t *testing.T, dir string, schemas ...Schema) *DB {
	t.Helper()
	d, err := Open(t.Context(), dir, schemas...)
	check(t, err)
	t.Cleanup(func() { d.Close() })
	return d
}

// privateDir is storetest.Dir, which this package cannot import.
func privateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	check(t, os.Chmod(dir, 0700))
	return dir
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func add(text string) func(*Tx) error {
	return func(tx *Tx) error {
		_, err := tx.Exec(`INSERT INTO notes(text) VALUES(?)`, text)
		return err
	}
}

func all(t *testing.T, d *DB) (out []string) {
	t.Helper()
	check(t, d.Read(t.Context(), func(tx *Tx) error {
		rows, err := tx.Query(`SELECT text FROM notes ORDER BY id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			check(t, rows.Scan(&s))
			out = append(out, s)
		}
		return rows.Err()
	}))
	return out
}

func TestPrivateFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state with spaces #1")
	check(t, os.Mkdir(dir, 0700))
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	check(t, open(t, dir).Close())
	path := filepath.Join(dir, "core.db")
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("database is not private", err)
	}
	refused := func(why string) {
		t.Helper()
		if d, err := Open(t.Context(), dir); err == nil {
			d.Close()
			t.Fatal(why)
		}
	}
	check(t, os.Rename(path, path+".original"))
	check(t, os.Symlink(path+".original", path))
	refused("followed a symbolic link")
	check(t, os.Remove(path))
	check(t, os.Chmod(dir, 0755))
	refused("used a shared directory")
}

func TestSettings(t *testing.T) {
	d := open(t, privateDir(t))
	for name, want := range map[string]string{"auto_vacuum": "2", "journal_mode": "wal", "synchronous": "2", "foreign_keys": "1", "busy_timeout": "5000"} {
		for _, db := range []string{"write", "read"} {
			run := d.Write
			if db == "read" {
				run = d.Read
			}
			var got string
			check(t, run(t.Context(), func(tx *Tx) error { return tx.QueryRow("PRAGMA " + name).Scan(&got) }))
			if got != want {
				t.Errorf("%s connection: %s is %s", db, name, got)
			}
		}
	}
}

func TestWritesKeepOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := open(t, privateDir(t), testSchema)
		release := make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() { check(t, d.Write(t.Context(), func(*Tx) error { <-release; return nil })) })
		synctest.Wait()
		var want []string
		for i := range 20 {
			text := string(rune('a' + i))
			want = append(want, text)
			wg.Go(func() { check(t, d.Write(t.Context(), add(text))) })
			synctest.Wait()
		}
		close(release)
		wg.Wait()
		if got := all(t, d); !slices.Equal(got, want) {
			t.Fatal(got)
		}
	})
}

func TestRollback(t *testing.T) {
	d := open(t, privateDir(t), testSchema)
	var woken []string
	failed := errors.New("failed")
	err := d.Write(t.Context(), func(tx *Tx) error {
		tx.AfterCommit(func() { woken = append(woken, "rolled back") })
		return errors.Join(add("rolled back")(tx), failed)
	})
	if !errors.Is(err, failed) {
		t.Fatal(err)
	}
	func() {
		defer func() { _ = recover() }()
		_ = d.Write(t.Context(), func(tx *Tx) error {
			tx.AfterCommit(func() { woken = append(woken, "panicked") })
			check(t, add("panicked")(tx))
			panic("in a write")
		})
	}()
	check(t, d.Write(t.Context(), func(tx *Tx) error {
		tx.AfterCommit(func() {
			// The change is visible and another write is possible.
			if len(all(t, d)) != 1 {
				t.Error("woken before the commit")
			}
			woken = append(woken, "committed")
		})
		return add("committed")(tx)
	}))
	if got := all(t, d); !slices.Equal(got, []string{"committed"}) || !slices.Equal(woken, got) {
		t.Fatal(got, woken)
	}
}

func TestCancelOnlyStopsWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := open(t, privateDir(t), testSchema)
		first, cancelFirst := context.WithCancel(t.Context())
		waiting, cancelWaiting := context.WithCancel(t.Context())
		release := make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() {
			check(t, d.Write(first, func(tx *Tx) error { <-release; return add("started")(tx) }))
		})
		synctest.Wait()
		wg.Go(func() {
			if err := d.Write(waiting, add("waited")); !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
		})
		synctest.Wait()
		cancelFirst()
		cancelWaiting()
		synctest.Wait()
		close(release)
		wg.Wait()
		if err := d.Write(waiting, add("cancelled before")); !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
		if got := all(t, d); !slices.Equal(got, []string{"started"}) {
			t.Fatal(got)
		}
	})
}

func TestQueueLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := open(t, privateDir(t), testSchema)
		release := make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() { check(t, d.Write(t.Context(), func(*Tx) error { <-release; return nil })) })
		synctest.Wait()
		for range maxWaiting {
			wg.Go(func() { check(t, d.Write(t.Context(), func(*Tx) error { return nil })) })
		}
		synctest.Wait()
		if err := d.Write(t.Context(), add("one too many")); !errors.Is(err, problem.Busy) {
			t.Error(err)
		}
		close(release)
		wg.Wait()
		check(t, d.Write(t.Context(), add("later")))
	})
}

func TestReadIsOneSnapshot(t *testing.T) {
	d := open(t, privateDir(t), testSchema)
	check(t, d.Write(t.Context(), add("before")))
	count := func(tx *Tx) (n int) {
		check(t, tx.QueryRow(`SELECT count(*) FROM notes`).Scan(&n))
		return n
	}
	check(t, d.Read(t.Context(), func(tx *Tx) error {
		first := count(tx)
		check(t, d.Write(t.Context(), add("during")))
		if again := count(tx); first != 1 || again != 1 {
			t.Error("a read saw two states", first, again)
		}
		if err := add("in a read")(tx); err == nil {
			t.Error("wrote in a read")
		}
		return nil
	}))
}

func TestClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := open(t, privateDir(t), testSchema)
		release := make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() { check(t, d.Write(t.Context(), func(tx *Tx) error { <-release; return add("running")(tx) })) })
		synctest.Wait()
		wg.Go(func() {
			if err := d.Write(t.Context(), add("waiting")); !errors.Is(err, ErrClosed) {
				t.Error(err)
			}
		})
		synctest.Wait()
		wg.Go(func() { check(t, d.Close()) })
		synctest.Wait()
		close(release)
		wg.Wait()
		check(t, d.Close())
		if err := d.Read(t.Context(), func(*Tx) error { return nil }); !errors.Is(err, ErrClosed) {
			t.Error(err)
		}
	})
}

func TestReceipts(t *testing.T) {
	d := open(t, privateDir(t))
	r := Request{Scope: "pr-1", Actor: "owner", Operation: "create member", Key: "k", Digest: [32]byte{1}}
	replay := func(r Request) (result string, found bool, err error) {
		err = d.Write(t.Context(), func(tx *Tx) (err error) {
			result, found, err = Replay(tx, r)
			return err
		})
		return
	}
	if _, found, err := replay(r); found || err != nil {
		t.Fatal(found, err)
	}
	check(t, d.Write(t.Context(), func(tx *Tx) error { return Save(tx, r, "mb-1") }))
	if got, found, err := replay(r); got != "mb-1" || !found || err != nil {
		t.Fatal(got, found, err)
	}
	other := r
	other.Digest = [32]byte{2}
	if _, _, err := replay(other); !errors.Is(err, ErrConflict) || !errors.Is(err, problem.Conflict) {
		t.Fatal(err)
	}
	for _, change := range []func(*Request){
		func(r *Request) { r.Scope = "pr-2" }, func(r *Request) { r.Actor = "ag-1" }, func(r *Request) { r.Operation = "send" }, func(r *Request) { r.Key = "k2" },
	} {
		other := r
		change(&other)
		if _, found, err := replay(other); found || err != nil {
			t.Error("another request matched", other)
		}
	}
	r.Key = ""
	if _, _, err := replay(r); !errors.Is(err, problem.Invalid) {
		t.Fatal(err)
	}
}

func TestSchemaFiles(t *testing.T) {
	dir := privateDir(t)
	check(t, open(t, dir, testSchema).Close())
	check(t, open(t, dir, testSchema).Close())
	if _, err := Open(t.Context(), dir, notes(`CREATE TABLE notes (id INTEGER PRIMARY KEY) STRICT`)); err == nil {
		t.Fatal("accepted an edited schema file")
	}
	more := Schema{Module: "notes", Files: fstest.MapFS{
		"schema/001.sql": testSchema.Files.(fstest.MapFS)["schema/001.sql"],
		"schema/002.sql": {Data: []byte(`ALTER TABLE notes ADD COLUMN at INTEGER`)},
	}}
	d := open(t, dir, more)
	check(t, d.Write(t.Context(), func(tx *Tx) error { _, err := tx.Exec(`INSERT INTO notes(text, at) VALUES('x', 1)`); return err }))
	check(t, d.Close())
	// The previous release continues on this database after a failed upgrade.
	d = open(t, dir, testSchema)
	check(t, d.Write(t.Context(), func(tx *Tx) error { _, err := tx.Exec(`INSERT INTO notes(text) VALUES('y')`); return err }))
	check(t, d.Close())
	gap := Schema{Module: "gap", Files: fstest.MapFS{"schema/002.sql": {Data: []byte(`SELECT 1`)}}}
	if _, err := Open(t.Context(), dir, more, gap); err == nil {
		t.Fatal("accepted a gap in the numbers")
	}
}

// A change that the previous version can't work with.
func TestBreakingSchemaFile(t *testing.T) {
	first := fstest.MapFS{"schema/001.sql": {Data: []byte(`CREATE TABLE notes (id INTEGER PRIMARY KEY, text TEXT NOT NULL) STRICT;
CREATE TABLE marks (note INTEGER NOT NULL REFERENCES notes (id) ON DELETE CASCADE) STRICT`)}}
	with := func(second string) Schema {
		return Schema{Module: "notes", Files: fstest.MapFS{"schema/001.sql": first["schema/001.sql"], "schema/002.sql": {Data: []byte(second)}}}
	}
	dir := privateDir(t)
	old := Schema{Module: "notes", Files: first}
	d := open(t, dir, old)
	check(t, d.Write(t.Context(), func(tx *Tx) error {
		_, err := tx.Exec(`INSERT INTO notes(id, text) VALUES(1, 'x'); INSERT INTO marks(note) VALUES(1)`)
		return err
	}))
	check(t, d.Close())
	const replace = `CREATE TABLE new (id INTEGER PRIMARY KEY, words TEXT NOT NULL) STRICT;
INSERT INTO new SELECT id, text FROM notes%s; DROP TABLE notes; ALTER TABLE new RENAME TO notes`

	// A change that loses a row which something refers to isn't made at all.
	if err := Try(t.Context(), dir, with("-- data: 2\n"+fmt.Sprintf(replace, " WHERE id=7"))); err == nil || !strings.Contains(err.Error(), "marks") {
		t.Fatal(err)
	}
	check(t, Try(t.Context(), dir, old))

	next := with("-- data: 2\n" + fmt.Sprintf(replace, ""))
	check(t, Try(t.Context(), dir, next))
	d = open(t, dir, next)
	var marks, on int
	check(t, d.Read(t.Context(), func(tx *Tx) error {
		return tx.QueryRow(`SELECT count(*) FROM marks m JOIN notes n ON n.id=m.note WHERE n.words='x'`).Scan(&marks)
	}))
	check(t, d.write.QueryRow(`PRAGMA foreign_keys`).Scan(&on))
	if marks != 1 || on != 1 {
		t.Fatal(marks, on)
	}
	check(t, d.Close())

	if _, err := Open(t.Context(), dir, old); !errors.Is(err, ErrNewerData) {
		t.Fatal("the previous version opened it", err)
	}
	check(t, Try(t.Context(), dir, next)) // Nothing was changed by that.
	if err := Try(t.Context(), privateDir(t), next); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("tried a database that isn't there", err)
	}
}

func TestDataNumbers(t *testing.T) {
	module := func(name string, files ...string) Schema {
		m := fstest.MapFS{}
		for i, text := range files {
			m[fmt.Sprintf("schema/%03d.sql", i+1)] = &fstest.MapFile{Data: []byte(text)}
		}
		return Schema{Module: name, Files: m}
	}
	for _, c := range []struct {
		schemas []Schema
		want    int // 0 if it is refused.
	}{
		{[]Schema{module("a", "SELECT 1")}, 1},
		{[]Schema{module("a", "SELECT 1", "-- data: 3\nSELECT 1"), module("b", "SELECT 1", "-- data: 2\nSELECT 1")}, 3},
		{[]Schema{module("a", "SELECT 1", "-- data: 2\nSELECT 1"), module("b", "SELECT 1", "-- data: 2\nSELECT 1")}, 0},
		{[]Schema{module("a", "SELECT 1", "-- data: 3\nSELECT 1")}, 0},
		{[]Schema{module("a", "SELECT 1", "-- data: 1\nSELECT 1")}, 0},
		{[]Schema{module("a", "SELECT 1", "SELECT 1; -- data: 2\n")}, 0},
	} {
		got, err := Data(c.schemas...)
		if got != c.want || (err == nil) != (c.want > 0) {
			t.Errorf("%v: got %d, %v", c, got, err)
		}
	}

	// Tests of a module open only what it needs.
	check(t, open(t, privateDir(t), module("a", "SELECT 1", "-- data: 3\nSELECT 1")).Close())

	// The tables of the store count too.
	before := own
	defer func() { own = before }()
	own = module("store", "SELECT 1", "-- data: 2\nSELECT 1")
	if got, err := Data(module("a", "SELECT 1")); got != 2 || err != nil {
		t.Error(got, err)
	}
}

func TestSlowWriteIsLogged(t *testing.T) {
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(old)
	d := open(t, privateDir(t))
	check(t, d.Write(t.Context(), func(*Tx) error { time.Sleep(slowWrite + 10*time.Millisecond); return nil }))
	if !strings.Contains(log.String(), "slow database write") || !strings.Contains(log.String(), "store_test.go") {
		t.Fatal(log.String())
	}
}

// The cases that need a process of their own. TestProcess runs them.
var processes = map[string]func(*testing.T, *DB, string){
	"stop": func(t *testing.T, d *DB, point string) {
		faulttest.StopAt(point)
		check(t, d.Write(t.Context(), func(tx *Tx) error {
			return errors.Join(add("one")(tx), Save(tx, Request{Key: "k"}, "one"))
		}))
	},
	"batch": func(t *testing.T, d *DB, point string) {
		check(t, d.Close())
		synctest.Test(t, func(t *testing.T) {
			d := open(t, os.Getenv("STORE_TEST_DIR"), testSchema) // Its channels must belong to the test.
			faulttest.StopAt(point)
			write := func(tx *Tx) error { tx.AfterCommit(func() { fmt.Println("told") }); return add("one")(tx) }
			together(t, d, write, write, write)
		})
	},
	"nested": func(t *testing.T, d *DB, _ string) {
		_ = d.Write(t.Context(), func(*Tx) error { return d.Write(t.Context(), add("nested")) })
	},
}

func TestProcess(t *testing.T) {
	name, arg, _ := strings.Cut(os.Getenv("STORE_TEST"), ",")
	if run := processes[name]; run != nil {
		run(t, open(t, os.Getenv("STORE_TEST_DIR"), testSchema), arg)
	}
}

func process(t *testing.T, dir, name string) (string, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestProcess$", "-test.timeout=20s")
	cmd.Env = append(os.Environ(), "STORE_TEST="+name, "STORE_TEST_DIR="+dir)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// stopped runs a process that must end at a crash point.
func stopped(t *testing.T, dir, name string) string {
	t.Helper()
	out, err := process(t, dir, name)
	if exit := new(exec.ExitError); !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("%s: not stopped: %v\n%s", name, err, out)
	}
	return out
}

// A crash saves all writes of a shared commit or none, and until it is over nobody
// is told.
func TestStopInSharedCommit(t *testing.T) {
	for point, want := range map[string]int{"store/write/before-commit": 0, "store/write/after-commit": 3} {
		dir := privateDir(t)
		out := stopped(t, dir, "batch,"+point)
		if got := len(all(t, open(t, dir, testSchema))); got != want || strings.Contains(out, "told") {
			t.Errorf("%s: %d notes\n%s", point, got, out)
		}
	}
}

func TestStopAtEachPoint(t *testing.T) {
	for point, want := range map[string]int{"store/write/before-commit": 0, "store/write/after-commit": 1} {
		dir := privateDir(t)
		stopped(t, dir, "stop,"+point)
		d := open(t, dir, testSchema)
		var found bool
		check(t, d.Read(t.Context(), func(tx *Tx) (err error) { _, found, err = Replay(tx, Request{Key: "k"}); return err }))
		if got := len(all(t, d)); got != want || found != (want == 1) {
			t.Errorf("%s: %d notes, receipt %v", point, got, found)
		}
		check(t, d.Write(t.Context(), add("still works")))
	}
}

func TestSecondProcessIsRefused(t *testing.T) {
	dir := privateDir(t)
	d := open(t, dir, testSchema)
	if out, err := process(t, dir, "stop,none"); err == nil || !strings.Contains(out, ErrLocked.Error()) {
		t.Fatal(err, out)
	}
	check(t, d.Close())
	if out, err := process(t, dir, "stop,none"); err != nil {
		t.Fatal(err, out)
	}
}

func TestNestedWriteFailsWithStacks(t *testing.T) {
	out, err := process(t, privateDir(t), "nested")
	if err == nil || !strings.Contains(out, "a write is stuck") || !strings.Contains(out, "store_test.go") {
		t.Fatal(err, out)
	}
}

func TestReclaim(t *testing.T) {
	dir := privateDir(t)
	d := open(t, dir, testSchema)

	// No-op when there are no free pages.
	check(t, d.Reclaim(t.Context(), 128))

	// Populate enough data to allocate hundreds of pages, then delete it.
	blob := strings.Repeat("x", 3500)
	check(t, d.Write(t.Context(), func(tx *Tx) error {
		for i := range 300 {
			if _, err := tx.Exec(`INSERT INTO notes(text) VALUES(?)`, fmt.Sprintf("%03d-%s", i, blob)); err != nil {
				return err
			}
		}
		return nil
	}))
	check(t, d.Write(t.Context(), func(tx *Tx) error {
		_, err := tx.Exec(`DELETE FROM notes`)
		return err
	}))

	counts := func() (pages, free int) {
		t.Helper()
		check(t, d.Read(t.Context(), func(tx *Tx) error {
			if err := tx.QueryRow(`PRAGMA page_count`).Scan(&pages); err != nil {
				return err
			}
			return tx.QueryRow(`PRAGMA freelist_count`).Scan(&free)
		}))
		return pages, free
	}
	pagesBefore, freeBefore := counts()
	if freeBefore < 200 {
		t.Fatalf("expected >=200 free pages after delete, got %d (total %d)", freeBefore, pagesBefore)
	}

	// Respects page bound (16 pages).
	check(t, d.Reclaim(t.Context(), 16))
	pagesMid, freeMid := counts()
	if pagesBefore-pagesMid != 16 || freeBefore-freeMid != 16 {
		t.Fatalf("bounded reclaim: pages %d->%d, free %d->%d", pagesBefore, pagesMid, freeBefore, freeMid)
	}

	// Reclaims remaining free pages across multiple 64-page slices, concurrently with normal writes.
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 20 {
			check(t, d.Write(t.Context(), add(fmt.Sprintf("live-%d", i))))
		}
	})
	check(t, d.Reclaim(t.Context(), 1024))
	wg.Wait()
	pagesAfter, freeAfter := counts()
	if pagesAfter >= pagesMid || freeAfter >= freeMid {
		t.Fatalf("expected further reclamation: pages %d->%d, free %d->%d", pagesMid, pagesAfter, freeMid, freeAfter)
	}
	if got := all(t, d); len(got) != 20 {
		t.Fatalf("expected 20 live rows after concurrent reclaim, got %d", len(got))
	}
}

func TestReclaimWithFailedSibling(t *testing.T) {
	d := open(t, privateDir(t), testSchema)
	blob := strings.Repeat("y", 3500)
	check(t, d.Write(t.Context(), func(tx *Tx) error {
		for i := range 150 {
			if _, err := tx.Exec(`INSERT INTO notes(text) VALUES(?)`, fmt.Sprintf("%03d-%s", i, blob)); err != nil {
				return err
			}
		}
		return nil
	}))
	check(t, d.Write(t.Context(), func(tx *Tx) error { _, err := tx.Exec(`DELETE FROM notes`); return err }))
	var before int
	check(t, d.Read(t.Context(), func(tx *Tx) error { return tx.QueryRow(`PRAGMA freelist_count`).Scan(&before) }))

	// Hold a batch open, join with Reclaim and a failing write, then let the batch commit.
	entered, release := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		check(t, d.Write(t.Context(), func(tx *Tx) error {
			close(entered)
			<-release
			return add("kept")(tx)
		}))
	})
	<-entered
	var failErr error
	wg.Go(func() {
		failErr = d.Write(t.Context(), func(tx *Tx) error {
			if err := add("rolled-back")(tx); err != nil {
				return err
			}
			return errors.New("abort sibling")
		})
	})
	wg.Go(func() { check(t, d.Reclaim(t.Context(), 64)) })
	time.Sleep(15 * time.Millisecond)
	close(release)
	wg.Wait()
	if failErr == nil {
		t.Fatal("expected sibling write to fail")
	}
	var after int
	check(t, d.Read(t.Context(), func(tx *Tx) error { return tx.QueryRow(`PRAGMA freelist_count`).Scan(&after) }))
	if after >= before {
		t.Fatalf("expected freelist to shrink: %d -> %d", before, after)
	}
	if got := all(t, d); !slices.Equal(got, []string{"kept"}) {
		t.Fatalf("unexpected rows after shared commit with reclaim: %v", got)
	}
}

func TestReclaimLegacyDatabase(t *testing.T) {
	dir := privateDir(t)
	path := filepath.Join(dir, "core.db")
	check(t, os.WriteFile(path, nil, 0600))
	// Simulate an existing database created before auto_vacuum=INCREMENTAL.
	raw, err := connect(path, "immediate", "busy_timeout(5000)", "journal_mode(WAL)", "synchronous(FULL)", "foreign_keys(ON)")
	check(t, err)
	_, err = raw.Exec(`CREATE TABLE legacy (id INTEGER PRIMARY KEY)`)
	check(t, err)
	check(t, raw.Close())

	d := open(t, dir, testSchema)
	var mode int
	check(t, d.Read(t.Context(), func(tx *Tx) error { return tx.QueryRow(`PRAGMA auto_vacuum`).Scan(&mode) }))
	if mode != 0 {
		t.Fatalf("legacy database auto_vacuum=%d, want 0", mode)
	}
	check(t, d.Reclaim(t.Context(), 128))
}
