package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"testing/fstest"
)

func TestCacheableSQL(t *testing.T) {
	good := []string{
		"SELECT 1",
		"  -- comment\nSELECT id FROM notes WHERE id=?",
		"WITH cte AS (SELECT 1) SELECT * FROM cte",
		"INSERT INTO notes(text) VALUES(?)",
		"UPDATE notes SET text=? WHERE id=?",
		"DELETE FROM notes WHERE id=?",
		"REPLACE INTO notes(id,text) VALUES(?,?)",
		"SAVEPOINT write",
		"RELEASE write",
		"ROLLBACK TO write",
	}
	for _, q := range good {
		if !cacheableSQL(q) {
			t.Errorf("expected cacheable: %q", q)
		}
	}
	bad := []string{
		"",
		"PRAGMA freelist_count",
		"PRAGMA incremental_vacuum(64)",
		"CREATE TABLE x(id INTEGER)",
		"ALTER TABLE notes ADD COLUMN x TEXT",
		"DROP TABLE notes",
		"VACUUM",
		"BEGIN IMMEDIATE",
		"COMMIT",
		"ROLLBACK",
		"ROLLBACK TO write; RELEASE write",
		"SELECT 1; SELECT 2",
	}
	for _, q := range bad {
		if cacheableSQL(q) {
			t.Errorf("expected uncacheable: %q", q)
		}
	}
}

func TestStmtCacheBoundedAndConstantOnly(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	dsn := "file:" + filepath.Join(dir, "cache.db") + "?_pragma=journal_mode(WAL)"
	const limit = 8
	sqlDB, err := openCached(dsn, limit)
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	sqlDB.SetMaxOpenConns(1)

	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, `CREATE TABLE kv(k INTEGER PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatal(err)
	}

	var cc *cachedConn
	if err := conn.Raw(func(driverConn any) error {
		cc = driverConn.(*cachedConn)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(cc.stmts) != 0 {
		t.Fatalf("DDL was cached: %d", len(cc.stmts))
	}

	// Run a hot constant statement twice so it enters the cache.
	const hotInsert = `INSERT OR REPLACE INTO kv(k, v) VALUES(?, ?)`
	for i := range 3 {
		if _, err := conn.ExecContext(ctx, hotInsert, i, fmt.Sprintf("v%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := cc.stmts[hotInsert]; !ok {
		t.Fatal("hot constant statement was not cached")
	}

	// One-off dynamic SQL strings must never enter the cache or evict hot statements.
	for i := range 200 {
		var n int
		if err := conn.QueryRowContext(ctx, fmt.Sprintf(`SELECT k FROM kv WHERE k=%d`, i%3)).Scan(&n); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := cc.stmts[hotInsert]; !ok {
		t.Fatal("one-off dynamic queries evicted hot constant statement")
	}
	if len(cc.stmts) > 4 { // Only the 3 unique strings (i%3) repeated >1x + hotInsert.
		t.Fatalf("unexpected cache size after repeated 3 mod queries: %d", len(cc.stmts))
	}

	// 50 distinct one-off queries (each executed once) must not enter the cache at all.
	before := len(cc.stmts)
	for i := range 50 {
		var n int
		if err := conn.QueryRowContext(ctx, fmt.Sprintf(`SELECT %d + k FROM kv WHERE k=0`, 1000+i)).Scan(&n); err != nil {
			t.Fatal(err)
		}
	}
	if len(cc.stmts) != before {
		t.Fatalf("one-off queries entered cache: before=%d after=%d", before, len(cc.stmts))
	}

	// Repeated distinct queries above limit must stay bounded at limit and evict cleanly.
	for i := range limit * 3 {
		q := fmt.Sprintf(`SELECT k + %d FROM kv WHERE k=?`, i)
		for range 2 {
			var n int
			if err := conn.QueryRowContext(ctx, q, 1).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 1+i {
				t.Fatalf("got %d, want %d", n, 1+i)
			}
		}
		if len(cc.stmts) > limit {
			t.Fatalf("cache grew past limit: %d > %d", len(cc.stmts), limit)
		}
	}
	if len(cc.stmts) != limit {
		t.Fatalf("expected full bounded cache of %d, got %d", limit, len(cc.stmts))
	}

	// Nested open Rows using the exact same cached query on one connection must not corrupt each other.
	const nestedQ = `SELECT k, v FROM kv WHERE k>=? ORDER BY k`
	for range 2 { // Prime into cache.
		r, err := conn.QueryContext(ctx, nestedQ, 0)
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Close()
	}
	outer, err := conn.QueryContext(ctx, nestedQ, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer outer.Close()
	outerCount := 0
	for outer.Next() {
		var ok int
		var ov string
		if err := outer.Scan(&ok, &ov); err != nil {
			t.Fatal(err)
		}
		outerCount++
		inner, err := conn.QueryContext(ctx, nestedQ, ok)
		if err != nil {
			t.Fatal(err)
		}
		innerCount := 0
		for inner.Next() {
			var ik int
			var iv string
			if err := inner.Scan(&ik, &iv); err != nil {
				t.Fatal(err)
			}
			innerCount++
		}
		if err := errors.Join(inner.Err(), inner.Close()); err != nil {
			t.Fatal(err)
		}
		if innerCount != 3-ok {
			t.Fatalf("innerCount for k=%d: got %d, want %d", ok, innerCount, 3-ok)
		}
	}
	if err := outer.Err(); err != nil || outerCount != 3 {
		t.Fatalf("outerCount=%d err=%v", outerCount, err)
	}
}

func TestStmtCacheSavepoints(t *testing.T) {
	db := open(t, privateDir(t), testSchema)
	ctx := t.Context()

	// Prime statements (INSERT, SELECT, SAVEPOINT write, RELEASE write, ROLLBACK TO write).
	for i := range 3 {
		if err := db.Write(ctx, func(tx *Tx) error {
			_, err := tx.Exec(`INSERT INTO notes(text) VALUES(?)`, fmt.Sprintf("prime-%d", i))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Run a shared batch with a succeeding sibling, a failing sibling, a panicking sibling,
	// and another succeeding sibling all reusing the same cached INSERT statement.
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var wg sync.WaitGroup
	errFail := errors.New("rollback me")
	var errA, errB, errC error
	var panicked bool

	wg.Add(1)
	go func() {
		defer wg.Done()
		errA = db.Write(ctx, func(tx *Tx) error {
			if _, err := tx.Exec(`INSERT INTO notes(text) VALUES(?)`, "keep-A"); err != nil {
				return err
			}
			close(firstStarted)
			<-releaseFirst
			return nil
		})
	}()
	<-firstStarted

	wg.Add(3)
	go func() {
		defer wg.Done()
		errB = db.Write(ctx, func(tx *Tx) error {
			if _, err := tx.Exec(`INSERT INTO notes(text) VALUES(?)`, "drop-B"); err != nil {
				return err
			}
			return errFail
		})
	}()
	go func() {
		defer wg.Done()
		defer func() {
			if recover() != nil {
				panicked = true
			}
		}()
		_ = db.Write(ctx, func(tx *Tx) error {
			if _, err := tx.Exec(`INSERT INTO notes(text) VALUES(?)`, "drop-panic"); err != nil {
				return err
			}
			panic("boom")
		})
	}()
	go func() {
		defer wg.Done()
		errC = db.Write(ctx, func(tx *Tx) error {
			_, err := tx.Exec(`INSERT INTO notes(text) VALUES(?)`, "keep-C")
			return err
		})
	}()

	for db.waiting.Load() < 3 {
		// Wait until all 3 siblings are queued to join the shared batch.
	}
	close(releaseFirst)
	wg.Wait()

	if errA != nil || !errors.Is(errB, errFail) || !panicked || errC != nil {
		t.Fatalf("errA=%v errB=%v panicked=%v errC=%v", errA, errB, panicked, errC)
	}

	// Reuse the same cached statements again after savepoint rollbacks.
	if err := db.Write(ctx, func(tx *Tx) error {
		_, err := tx.Exec(`INSERT INTO notes(text) VALUES(?)`, "after")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	got := all(t, db)
	var kept []string
	for _, s := range got {
		if s == "drop-B" || s == "drop-panic" {
			t.Fatalf("rolled-back row persisted: %v", got)
		}
		if s == "keep-A" || s == "keep-C" || s == "after" {
			kept = append(kept, s)
		}
	}
	if len(kept) != 3 {
		t.Fatalf("missing committed rows: got %v", got)
	}
}

func TestStmtCacheFailedSharedCommit(t *testing.T) {
	deferredSchema := Schema{
		Module: "deferred",
		Files: fstest.MapFS{
			"schema/001.sql": {Data: []byte(`
				CREATE TABLE parents (id INTEGER PRIMARY KEY);
				CREATE TABLE children (id INTEGER PRIMARY KEY, parent INTEGER NOT NULL REFERENCES parents(id) DEFERRABLE INITIALLY DEFERRED);
			`)},
		},
	}
	db := open(t, privateDir(t), testSchema, deferredSchema)
	ctx := t.Context()

	// Prime cached statements on both write and read connections.
	for i := range 3 {
		if err := db.Write(ctx, func(tx *Tx) error {
			_, err := tx.Exec(`INSERT INTO notes(text) VALUES(?)`, fmt.Sprintf("init-%d", i))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.Write(ctx, func(tx *Tx) error {
			if _, err := tx.Exec(`INSERT INTO parents(id) VALUES(?)`, i+1); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO children(parent) VALUES(?)`, i+1)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Share one commit between a valid notes insert and a deferred FK violation
	// so SQLite fails COMMIT for the whole shared batch.
	started := make(chan struct{})
	release := make(chan struct{})
	var wg sync.WaitGroup
	var errGood, errBad error

	wg.Add(1)
	go func() {
		defer wg.Done()
		errGood = db.Write(ctx, func(tx *Tx) error {
			if _, err := tx.Exec(`INSERT INTO notes(text) VALUES(?)`, "shared-lost"); err != nil {
				return err
			}
			close(started)
			<-release
			return nil
		})
	}()
	<-started

	wg.Add(1)
	go func() {
		defer wg.Done()
		errBad = db.Write(ctx, func(tx *Tx) error {
			// Passes inside fn because the FK is DEFERRABLE INITIALLY DEFERRED, then fails at COMMIT.
			_, err := tx.Exec(`INSERT INTO children(parent) VALUES(?)`, 99999)
			return err
		})
	}()
	for db.waiting.Load() < 1 {
	}
	close(release)
	wg.Wait()

	if errGood == nil || errBad == nil {
		t.Fatalf("expected failed shared commit for both writers, got errGood=%v errBad=%v", errGood, errBad)
	}

	// Both the rolled-back row and the bad child must be absent, and subsequent
	// writes/reads reusing the same cached statements must succeed cleanly.
	for _, s := range all(t, db) {
		if s == "shared-lost" {
			t.Fatal("row from failed shared commit persisted")
		}
	}
	if err := db.Write(ctx, func(tx *Tx) error {
		_, err := tx.Exec(`INSERT INTO notes(text) VALUES(?)`, "recovered")
		return err
	}); err != nil {
		t.Fatalf("write after failed shared commit failed: %v", err)
	}
	found := false
	for _, s := range all(t, db) {
		if s == "recovered" {
			found = true
		}
	}
	if !found {
		t.Fatal("row written after failed shared commit not found")
	}
}

func TestStmtCacheClose(t *testing.T) {
	db, err := Open(t.Context(), privateDir(t), testSchema)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// Prime write and read statement caches across all reader connections.
	for i := range 5 {
		if err := db.Write(ctx, func(tx *Tx) error {
			_, err := tx.Exec(`INSERT INTO notes(text) VALUES(?)`, fmt.Sprintf("n%d", i))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	var wg sync.WaitGroup
	ready := make(chan struct{}, maxReaders+2)
	for range maxReaders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			first := true
			for {
				err := db.Read(ctx, func(tx *Tx) error {
					var n int
					return tx.QueryRow(`SELECT count(*) FROM notes`).Scan(&n)
				})
				if first {
					ready <- struct{}{}
					first = false
				}
				if err != nil {
					return
				}
			}
		}()
	}
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			first := true
			for i := 0; ; i++ {
				err := db.Write(ctx, func(tx *Tx) error {
					_, err := tx.Exec(`INSERT INTO notes(text) VALUES(?)`, fmt.Sprintf("w%d", i))
					return err
				})
				if first {
					ready <- struct{}{}
					first = false
				}
				if err != nil {
					return
				}
			}
		}()
	}
	for range maxReaders + 2 {
		<-ready
	}

	if err := db.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	cancel()
	wg.Wait()

	if err := db.Read(t.Context(), func(*Tx) error { return nil }); !errors.Is(err, ErrClosed) {
		t.Fatalf("Read after Close: got %v, want ErrClosed", err)
	}
	if err := db.Write(t.Context(), func(*Tx) error { return nil }); !errors.Is(err, ErrClosed) {
		t.Fatalf("Write after Close: got %v, want ErrClosed", err)
	}
}
