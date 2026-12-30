package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/problem"
)

const (
	maxWaiting = 1024 // Writes waiting for their turn. More than this means something is stuck.
	maxReaders = 8
	slowWrite  = 100 * time.Millisecond
	stuckWrite = time.Second // Fails a test. Nothing but a mistake takes this long.
)

var (
	ErrLocked = errors.New("another Core already uses this state directory")
	ErrClosed = problem.Unavailable.Errorf("Core is stopping")
	errBusy   = problem.Busy.Errorf("too many writes are waiting")
)

// DB is Core's database. Only one process can have it open.
type DB struct {
	write, read *sql.DB
	lock        *os.File
	turn        chan *batch // Whoever takes its one value may write. Waiting is first come, first served.
	waiting     atomic.Int32
	closed      chan struct{}
	close       func() error
}

// Open locks the state directory, opens core.db in it and applies the schemas in
// the given order. The directory must be private to this user.
func Open(ctx context.Context, dir string, schemas ...Schema) (_ *DB, err error) {
	dir, err = filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() || !private(info) {
		return nil, errors.New("the state directory must exist and be private to its owner")
	}
	d := &DB{turn: make(chan *batch, 1), closed: make(chan struct{})}
	d.turn <- nil
	d.close = sync.OnceValue(d.shut)
	defer func() {
		if err != nil {
			_ = d.Close()
		}
	}()
	if d.lock, err = openPrivate(filepath.Join(dir, "core.lock")); err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(d.lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, ErrLocked
	}
	path := filepath.Join(dir, "core.db")
	f, err := openPrivate(path)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	if d.write, err = connect(path, "immediate",
		"busy_timeout(5000)", "auto_vacuum(INCREMENTAL)", "journal_mode(WAL)", "synchronous(FULL)", "foreign_keys(ON)"); err != nil {
		return nil, err
	}
	d.write.SetMaxOpenConns(1)
	if err := apply(ctx, d.write, append([]Schema{own}, schemas...)); err != nil {
		return nil, err
	}
	if d.read, err = connect(path, "deferred",
		"busy_timeout(5000)", "journal_mode(WAL)", "synchronous(FULL)", "foreign_keys(ON)", "query_only(ON)"); err != nil {
		return nil, err
	}
	d.read.SetMaxOpenConns(maxReaders)
	d.read.SetMaxIdleConns(maxReaders)
	return d, d.read.PingContext(ctx)
}

func connect(path, lock string, pragmas ...string) (*sql.DB, error) {
	q := url.Values{"mode": {"rw"}, "_txlock": {lock}, "_pragma": pragmas}
	return openCached((&url.URL{Scheme: "file", Path: path, RawQuery: q.Encode()}).String(), maxCachedStmts)
}

// openPrivate creates or opens a regular file that only its owner can access,
// whatever the umask is. It does not follow a symbolic link.
func openPrivate(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || !private(info) {
		f.Close()
		return nil, fmt.Errorf("%s must be a regular file private to its owner", filepath.Base(path))
	}
	return f, nil
}

func private(info os.FileInfo) bool {
	return info.Mode().Perm()&0077 == 0 && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

// Close lets the current write finish and refuses all others.
func (d *DB) Close() error { return d.close() }

func (d *DB) shut() error {
	close(d.closed)
	for b := <-d.turn; b != nil; b = <-d.turn {
		d.commit(b)
	}
	// The turn is never given back.
	var errs []error
	for _, db := range []*sql.DB{d.read, d.write} {
		if db != nil {
			errs = append(errs, db.Close())
		}
	}
	if d.lock != nil {
		errs = append(errs, d.lock.Close())
	}
	return errors.Join(errs...)
}

// Write runs fn in the only write transaction and commits if fn returns nil.
//
// Writes run one at a time, in the order they arrive. Cancelling ctx only stops
// the waiting. Once fn has started it finishes, and when Write returns, fn has
// finished or will never run. Inside fn, use only tx. Calling Write again, or
// anything slow, holds up all of Core.
//
// Writes that wait at the same moment share one commit, because the disk needs
// longer for a commit than most writes for everything else. Each still succeeds or
// fails alone, and Write returns only after the commit.
func (d *DB) Write(ctx context.Context, fn func(*Tx) error) error {
	if d.waiting.Add(1) > maxWaiting {
		d.waiting.Add(-1)
		return errBusy
	}
	b, err := d.acquire(ctx)
	d.waiting.Add(-1)
	if err != nil {
		return err
	}
	tx := &Tx{ctx: context.WithoutCancel(ctx), write: true}
	if err := d.transact(b, tx, fn); err != nil {
		return err
	}
	for _, wake := range tx.wakes {
		wake()
	}
	return nil
}

func (d *DB) acquire(ctx context.Context) (*batch, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case <-d.closed:
		return nil, ErrClosed
	default:
	}
	select {
	case b := <-d.turn:
		return b, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-d.closed:
		return nil, ErrClosed
	}
}

// batch is a transaction that several writes share. Only whoever has the turn may
// use it. The others wait for done.
type batch struct {
	tx   *sql.Tx
	keep bool          // At least one write succeeded.
	err  error         // Nothing of the batch was saved.
	done chan struct{} // Closed when it is known how the batch ended.
}

// transact runs fn in the batch that came with the turn, or in a new one, and
// returns when that batch has ended.
func (d *DB) transact(b *batch, tx *Tx, fn func(*Tx) error) (err error) {
	if b == nil {
		b = &batch{done: make(chan struct{})}
		if b.tx, err = d.write.BeginTx(context.Background(), nil); err != nil {
			d.turn <- nil
			return err
		}
	}
	defer func() { // Also when fn panics.
		d.end(b)
		err = cmp.Or(b.err, err)
	}()
	tx.tx = b.tx
	return b.run(tx, fn)
}

// run undoes what fn did unless it succeeds, without touching the other writes.
func (b *batch) run(tx *Tx, fn func(*Tx) error) (err error) {
	defer logSlow(time.Now())
	if _, err := b.tx.Exec(`SAVEPOINT write`); err != nil {
		b.err = err
		return err
	}
	committed := false
	defer func() {
		// This fails if SQLite has given up the whole transaction, for example because
		// the disk is full.
		var failed error
		if !committed {
			_, failed = b.tx.Exec(`ROLLBACK TO write`)
		}
		if failed == nil {
			_, failed = b.tx.Exec(`RELEASE write`)
		}
		if failed != nil {
			b.err = errors.Join(err, failed)
		}
	}()
	if err := watched(tx, fn); err != nil {
		return err
	}
	committed = true
	b.keep = true
	return nil
}

// end passes the turn on and waits for the end of the batch. Everyone who is
// already waiting for the turn goes first and joins the batch. Then the turn comes
// back to one of its writers, who commits for all.
func (d *DB) end(b *batch) {
	if b.err != nil {
		d.commit(b)
		return
	}
	d.turn <- b
	select {
	case <-b.done:
	case next := <-d.turn:
		if next == b {
			d.commit(b)
		} else {
			d.turn <- next // Somebody else has committed b meanwhile.
		}
	}
}

// commit ends a batch and passes the turn on. Only whoever has the turn calls it.
func (d *DB) commit(b *batch) {
	start := time.Now()
	if b.err == nil && b.keep {
		fault.Point("store/write/before-commit")
		if b.err = b.tx.Commit(); b.err == nil {
			fault.Point("store/write/after-commit")
		}
	}
	_ = b.tx.Rollback() // Does nothing after a commit.
	if took := time.Since(start); took > slowWrite {
		slog.Warn("slow database commit", "took", took.Round(time.Millisecond))
	}
	close(b.done)
	d.turn <- nil
}

func logSlow(start time.Time) {
	if took := time.Since(start); took > slowWrite {
		_, file, line, _ := runtime.Caller(4) // Whoever called Write.
		slog.Warn("slow database write", "took", took.Round(time.Millisecond), "from", fmt.Sprintf("%s:%d", file, line))
	}
}

// watched ends a test whose write is stuck and prints all stacks. That finds a
// Write inside a write, which would otherwise wait for itself forever.
func watched(tx *Tx, fn func(*Tx) error) error {
	if testing.Testing() {
		defer time.AfterFunc(stuckWrite, func() {
			stacks := make([]byte, 1<<20)
			panic("a write is stuck:\n" + string(stacks[:runtime.Stack(stacks, true)]))
		}).Stop()
	}
	return fn(tx)
}

// Reclaim returns up to pages freed database pages to the file system, in small
// writes so active work is not held up. It does nothing if the database has no
// free pages or does not use incremental auto_vacuum.
func (d *DB) Reclaim(ctx context.Context, pages int) error {
	if pages <= 0 {
		return nil
	}
	var mode, free int
	err := d.Read(ctx, func(tx *Tx) error {
		if err := tx.QueryRow(`PRAGMA auto_vacuum`).Scan(&mode); err != nil {
			return err
		}
		return tx.QueryRow(`PRAGMA freelist_count`).Scan(&free)
	})
	if err != nil || mode != 2 || free == 0 {
		return err
	}
	const step = 64
	for left := pages; left > 0; {
		n := min(left, step)
		var more bool
		err := d.Write(ctx, func(tx *Tx) error {
			var before int
			if err := tx.QueryRow(`PRAGMA freelist_count`).Scan(&before); err != nil || before == 0 {
				return err
			}
			if _, err := tx.Exec(fmt.Sprintf(`PRAGMA incremental_vacuum(%d)`, n)); err != nil {
				return err
			}
			var after int
			if err := tx.QueryRow(`PRAGMA freelist_count`).Scan(&after); err != nil {
				return err
			}
			more = after > 0 && after < before
			return nil
		})
		if err != nil || !more {
			return err
		}
		left -= n
	}
	return nil
}

// Read runs fn on one consistent snapshot. It never waits for a write.
func (d *DB) Read(ctx context.Context, fn func(*Tx) error) error {
	select {
	case <-d.closed:
		return ErrClosed
	default:
	}
	tx, err := d.read.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return fn(&Tx{ctx: ctx, tx: tx})
}

// Tx is a transaction. It is valid until the function that received it returns.
type Tx struct {
	ctx   context.Context
	tx    *sql.Tx
	write bool
	wakes []func()
}

func (t *Tx) Exec(query string, args ...any) (sql.Result, error) {
	return t.tx.ExecContext(t.ctx, query, args...)
}

func (t *Tx) Query(query string, args ...any) (*sql.Rows, error) {
	return t.tx.QueryContext(t.ctx, query, args...)
}

func (t *Tx) QueryRow(query string, args ...any) *sql.Row {
	return t.tx.QueryRowContext(t.ctx, query, args...)
}

// AfterCommit runs wake after a successful commit, in the order of the calls. Use
// it only to make a worker look sooner. It can be lost in a crash, so the worker
// must also find its work without it. It must not block or write.
func (t *Tx) AfterCommit(wake func()) {
	if !t.write {
		panic("store: AfterCommit in a read")
	}
	t.wakes = append(t.wakes, wake)
}
