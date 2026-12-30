// Package state opens Gateway's own small database.
//
// Does: locks the state directory for one process and applies the schema files.
// Owns: gateway.db and the numbering of the schema files.
// Not here: queries. They are in the package that uses the table.
//
// Losing the database means pairing browsers again, nothing more.
package state

import (
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"syscall"

	_ "modernc.org/sqlite"
)

//go:embed schema
var schema embed.FS

var ErrLocked = errors.New("another Gateway already uses this state directory")

// Dir is a locked state directory.
type Dir struct {
	Path string
	DB   *sql.DB // One connection, so statements run one after another. Close rows before the next one.
	lock *os.File
}

// Open locks dir, which must exist and be private to this user, and opens the
// database in it.
func Open(dir string) (_ *Dir, err error) {
	if err := checkPrivate(dir); err != nil {
		return nil, err
	}
	d := &Dir{Path: dir}
	defer func() {
		if err != nil {
			_ = d.Close()
		}
	}()
	if d.lock, err = create(filepath.Join(dir, "gateway.lock")); err != nil {
		return nil, err
	}
	if syscall.Flock(int(d.lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return nil, ErrLocked
	}
	// SQLite gives its other files the permissions of this one.
	path, err := filepath.Abs(filepath.Join(dir, "gateway.db"))
	if err != nil {
		return nil, err
	}
	f, err := create(path)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	q := url.Values{"mode": {"rw"}, "_txlock": {"immediate"}, "_pragma": {
		"busy_timeout(5000)", "auto_vacuum(INCREMENTAL)", "journal_mode(WAL)", "synchronous(FULL)", "foreign_keys(ON)"}}
	if d.DB, err = sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: q.Encode()}).String()); err != nil {
		return nil, err
	}
	d.DB.SetMaxOpenConns(1)
	return d, apply(d.DB)
}

func create(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
}

// checkPrivate refuses a directory that others can read, or that belongs to
// another user, such as when an administrator starts a command as root.
func checkPrivate(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("%s must be a directory that belongs to this user and is private", dir)
	}
	return nil
}

// apply runs the schema files that the database does not have yet.
func apply(db *sql.DB) error {
	names, err := fs.Glob(schema, "schema/*.sql")
	if err != nil {
		return err
	}
	var have int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&have); err != nil {
		return err
	}
	// A newer Gateway may have been here before a failed upgrade was taken back. Its
	// changes only add things, so this one works with them and leaves the number.
	for i, name := range names[min(have, len(names)):] {
		text, err := schema.ReadFile(name)
		if err != nil {
			return err
		}
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		if _, err = tx.Exec(string(text) + fmt.Sprintf("\nPRAGMA user_version=%d;", have+i+1)); err == nil {
			err = tx.Commit()
		}
		_ = tx.Rollback() // Does nothing after a commit.
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

func (d *Dir) Close() error {
	var errs []error
	if d.DB != nil {
		errs = append(errs, d.DB.Close())
	}
	if d.lock != nil {
		errs = append(errs, d.lock.Close())
	}
	return errors.Join(errs...)
}
