package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
)

//go:embed schema
var files embed.FS

var own = Schema{Module: "store", Files: files}

// Schema holds the tables of one module as schema/001.sql, schema/002.sql and so
// on. Each file is applied once. Don't use deferred constraints: they fail at the
// commit, which other writes share.
//
// A file after which the previous version can't work with the data starts with the
// line "-- data: N", where N is the next number over all modules.
type Schema struct {
	Module string
	Files  fs.FS
}

// ErrNewerData means that only a newer version can work with this database.
var ErrNewerData = errors.New("a newer version has changed this database. Start that version again, or return to the copy from before the upgrade")

var breaking = regexp.MustCompile(`^-- data: ([1-9][0-9]*)\n`)

// data returns the number that a schema file gives the database, or 0.
func data(text string) (int, error) {
	m := breaking.FindStringSubmatch(text)
	if m == nil {
		if strings.Contains(text, "-- data:") {
			return 0, errors.New(`"-- data: N" belongs into the first line`)
		}
		return 0, nil
	}
	return strconv.Atoi(m[1])
}

// Data returns the highest number of the schemas, which is also the newest data
// that they can read. It fails if two files share a number or one is missing.
func Data(schemas ...Schema) (int, error) {
	from := map[int]string{1: "the beginning"}
	for _, s := range schemas {
		names, err := fs.Glob(s.Files, "schema/*.sql")
		if err != nil {
			return 0, err
		}
		for _, name := range names {
			text, err := fs.ReadFile(s.Files, name)
			if err != nil {
				return 0, err
			}
			where := s.Module + ", " + name
			n, err := data(string(text))
			if err != nil {
				return 0, fmt.Errorf("%s: %w", where, err)
			}
			if n == 0 {
				continue
			}
			if other, taken := from[n]; taken {
				return 0, fmt.Errorf("%s and %s both have the data number %d", other, where, n)
			}
			from[n] = where
		}
	}
	for n := range len(from) {
		if _, ok := from[n+1]; !ok {
			return 0, fmt.Errorf("no schema file has the data number %d", n+1)
		}
	}
	return len(from), nil
}

// apply runs the files a database does not have yet, each in its own transaction.
func apply(ctx context.Context, db *sql.DB, schemas []Schema) error {
	const versions = `CREATE TABLE IF NOT EXISTS schema_files (
 module TEXT NOT NULL, file TEXT NOT NULL, digest BLOB NOT NULL, PRIMARY KEY (module, file)
) STRICT, WITHOUT ROWID`
	newest, err := Data(schemas...)
	if err != nil {
		return err
	}
	var have int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&have); err != nil {
		return err
	}
	if have > newest {
		return fmt.Errorf("%w. It has the data number %d, and this version reads up to %d", ErrNewerData, have, newest)
	}
	if _, err := db.ExecContext(ctx, versions); err != nil {
		return err
	}
	for _, s := range schemas {
		names, err := fs.Glob(s.Files, "schema/*.sql")
		if err != nil || len(names) == 0 {
			return errors.Join(err, fmt.Errorf("module %s has no schema files", s.Module))
		}
		for i, name := range names {
			if want := fmt.Sprintf("schema/%03d.sql", i+1); name != want {
				return fmt.Errorf("module %s: found %s, expected %s", s.Module, name, want)
			}
			text, err := fs.ReadFile(s.Files, name)
			if err != nil {
				return err
			}
			if err := applyFile(ctx, db, s.Module, strings.TrimPrefix(name, "schema/"), string(text)); err != nil {
				return fmt.Errorf("module %s, %s: %w", s.Module, name, err)
			}
		}
	}
	return nil
}

func applyFile(ctx context.Context, db *sql.DB, module, name, text string) (err error) {
	number, err := data(text)
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(text))
	var applied []byte
	switch err := db.QueryRowContext(ctx, `SELECT digest FROM schema_files WHERE module=? AND file=?`, module, name).Scan(&applied); {
	case err == nil && string(applied) == string(digest[:]):
		return nil
	case err == nil:
		return errors.New("changed after this database was created. Add a new file, or delete the database if it is only for development")
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	if number > 0 {
		// Replacing a table drops the old one, which would delete everything that
		// refers to it. SQLite ignores this setting inside a transaction.
		if _, err := db.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
			return err
		}
		defer func() {
			_, on := db.ExecContext(ctx, `PRAGMA foreign_keys=ON`)
			err = errors.Join(err, on)
		}()
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, text); err != nil {
		return err
	}
	if number > 0 {
		if err := intact(ctx, tx); err != nil {
			return err
		}
		// Files of different modules may run in another order than their numbers.
		var have int
		if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&have); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version=%d`, max(number, have))); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_files(module, file, digest) VALUES(?, ?, ?)`, module, name, digest[:]); err != nil {
		return err
	}
	return tx.Commit()
}

// intact fails if a row refers to another one that isn't there.
func intact(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) error {
	var table, parent string
	switch err := q.QueryRowContext(ctx, `SELECT "table", parent FROM pragma_foreign_key_check`).Scan(&table, &parent); {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	}
	return fmt.Errorf("a row of %s refers to a row of %s that is gone", table, parent)
}

// Try applies the schemas to a copy of a database and checks the result. An
// upgrade does this first, while the previous version is still at work.
func Try(ctx context.Context, dir string, schemas ...Schema) (err error) {
	d, err := Open(ctx, dir, schemas...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, d.Close()) }()
	var result string
	if err := d.write.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("the database is damaged: %s", result)
	}
	return intact(ctx, d.write)
}
