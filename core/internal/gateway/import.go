package gateway

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/acentricai/projects/core/internal/store"
)

// TEMPORARY. This file, its test with testdata/gateway.db, and the lines marked the same
// way in deploy/ go away when our own installation moves to the launcher.
//
// Until January 2027 Gateway was a program with a database of its own. When the installer
// replaces a release that still has it, it puts a copy of that database here.
const oldDatabase = "gateway-import.db"

// Import replaces what Core knows about browsers by what the old database says, and
// deletes the copy. Without a copy it does nothing. Call it before browsers can connect.
//
// It replaces instead of adding, because after going back to the old program and
// upgrading again, that one knows best who was removed.
func Import(ctx context.Context, db *store.DB, state string) error {
	path, err := filepath.Abs(filepath.Join(state, oldDatabase))
	if err != nil {
		return err
	}
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err := copyFrom(ctx, db, path); err != nil {
		return fmt.Errorf("importing the paired browsers from %s: %w", path, err)
	}
	// After a crash in between, the next start does the same again.
	for _, suffix := range []string{"-wal", "-shm", ""} {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func copyFrom(ctx context.Context, db *store.DB, path string) error {
	old, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw"}).String())
	if err != nil {
		return err
	}
	defer old.Close()
	type table struct {
		name, columns, where string
		rows                 [][]any
	}
	tables := []table{
		{name: "devices", columns: "id, name, token, created, last_used"},
		{name: "pairing_keys", columns: "id, issuer, key, expires"},
		{name: "removed_devices", columns: "id"},
	}
	var version int
	if err := old.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 2 { // Before, previews did not say whose Machine they show, and have to be opened again.
		tables = append(tables, table{name: "previews", columns: "secret, device, label, project, member, machine, port, pending, expires", where: ` WHERE member!=''`})
	}
	for i := range tables {
		if tables[i].rows, err = readAll(ctx, old, `SELECT `+tables[i].columns+` FROM `+tables[i].name+tables[i].where); err != nil {
			return err
		}
	}
	return db.Write(ctx, func(tx *store.Tx) error {
		for _, q := range []string{`DELETE FROM devices`, `DELETE FROM pairing_keys`, `DELETE FROM removed_devices`, `DELETE FROM previews`} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		for _, t := range tables {
			marks := strings.TrimSuffix(strings.Repeat("?, ", strings.Count(t.columns, ",")+1), ", ")
			for _, row := range t.rows {
				if _, err := tx.Exec(`INSERT INTO `+t.name+`(`+t.columns+`) VALUES(`+marks+`)`, row...); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func readAll(ctx context.Context, db *sql.DB, query string) (all [][]any, err error) {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		row, into := make([]any, len(columns)), make([]any, len(columns))
		for i := range row {
			into[i] = &row[i]
		}
		if err := rows.Scan(into...); err != nil {
			return nil, err
		}
		all = append(all, row)
	}
	return all, rows.Err()
}
