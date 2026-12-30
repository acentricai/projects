package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

//go:embed schema
var files embed.FS

var own = Schema{Module: "store", Files: files}

// Schema holds the tables of one module as schema/001.sql, schema/002.sql and so
// on. Each file is applied once. Don't use deferred constraints: they fail at the
// commit, which other writes share.
type Schema struct {
	Module string
	Files  fs.FS
}

// apply runs the files a database does not have yet, each in its own transaction.
func apply(ctx context.Context, db *sql.DB, schemas []Schema) error {
	const versions = `CREATE TABLE IF NOT EXISTS schema_files (
 module TEXT NOT NULL, file TEXT NOT NULL, digest BLOB NOT NULL, PRIMARY KEY (module, file)
) STRICT, WITHOUT ROWID`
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

func applyFile(ctx context.Context, db *sql.DB, module, name, text string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	digest := sha256.Sum256([]byte(text))
	var have []byte
	switch err := tx.QueryRowContext(ctx, `SELECT digest FROM schema_files WHERE module=? AND file=?`, module, name).Scan(&have); {
	case err == nil && string(have) == string(digest[:]):
		return nil
	case err == nil:
		return errors.New("changed after this database was created. Add a new file, or delete the database if it is only for development")
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	if _, err := tx.ExecContext(ctx, text); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_files(module, file, digest) VALUES(?, ?, ?)`, module, name, digest[:]); err != nil {
		return err
	}
	return tx.Commit()
}
