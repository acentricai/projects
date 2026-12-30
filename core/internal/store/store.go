package store

import (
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

	_ "modernc.org/sqlite"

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
	turn        chan struct{} // Holds one value while a write runs. Waiting is first come, first served.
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
	d := &DB{turn: make(chan struct{}, 1), closed: make(chan struct{})}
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
	if d.write, err = connect(path, "immediate"); err != nil {
		return nil, err
	}
	d.write.SetMaxOpenConns(1)
	if err := apply(ctx, d.write, append([]Schema{own}, schemas...)); err != nil {
		return nil, err
	}
	if d.read, err = connect(path, "deferred", "query_only(ON)"); err != nil {
		return nil, err
	}
	d.read.SetMaxOpenConns(maxReaders)
	d.read.SetMaxIdleConns(maxReaders)
	return d, d.read.PingContext(ctx)
}

func connect(path, lock string, more ...string) (*sql.DB, error) {
	pragmas := append([]string{"busy_timeout(5000)", "journal_mode(WAL)", "synchronous(FULL)", "foreign_keys(ON)"}, more...)
	q := url.Values{"mode": {"rw"}, "_txlock": {lock}, "_pragma": pragmas}
	return sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: q.Encode()}).String())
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
	d.turn <- struct{}{} // Never given back.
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
func (d *DB) Write(ctx context.Context, fn func(*Tx) error) error {
	if d.waiting.Add(1) > maxWaiting {
		d.waiting.Add(-1)
		return errBusy
	}
	err := d.acquire(ctx)
	d.waiting.Add(-1)
	if err != nil {
		return err
	}
	tx := &Tx{ctx: context.WithoutCancel(ctx), write: true}
	if err := d.transact(tx, fn); err != nil {
		return err
	}
	for _, wake := range tx.wakes {
		wake()
	}
	return nil
}

func (d *DB) acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-d.closed:
		return ErrClosed
	default:
	}
	select {
	case d.turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-d.closed:
		return ErrClosed
	}
}

func (d *DB) transact(tx *Tx, fn func(*Tx) error) (err error) {
	defer func() { <-d.turn }()
	defer logSlow(time.Now())
	if tx.tx, err = d.write.BeginTx(tx.ctx, nil); err != nil {
		return err
	}
	defer tx.tx.Rollback() // Also when fn panics. Does nothing after a commit.
	if err := watched(tx, fn); err != nil {
		return err
	}
	fault.Point("store/write/before-commit")
	if err := tx.tx.Commit(); err != nil {
		return err
	}
	fault.Point("store/write/after-commit")
	return nil
}

func logSlow(start time.Time) {
	if took := time.Since(start); took > slowWrite {
		_, file, line, _ := runtime.Caller(3) // Whoever called Write.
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
