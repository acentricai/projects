package state

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestOpen(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0750); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil {
		t.Fatal("others can read the directory")
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for range 2 { // The schema is applied once.
		d, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Open(dir); !errors.Is(err, ErrLocked) {
			t.Fatal(err)
		}
		files, _ := filepath.Glob(filepath.Join(dir, "*"))
		for _, f := range files {
			if info, err := os.Stat(f); err != nil || info.Mode().Perm() != 0600 {
				t.Fatal(f, info.Mode(), err)
			}
		}
		var av int
		if err := d.DB.QueryRow(`PRAGMA auto_vacuum`).Scan(&av); err != nil || av != 2 {
			t.Fatalf("auto_vacuum=%d, err=%v", av, err)
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// After a failed upgrade the older Gateway runs again, on a database that the
// newer one has already added to.
func TestOpenAfterNewer(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const newer = 1000
	exec := func(query string) {
		t.Helper()
		d, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		if _, err := d.DB.Exec(query); err != nil {
			t.Fatal(err)
		}
		var have int
		if err := d.DB.QueryRow(`PRAGMA user_version`).Scan(&have); err != nil || have != newer {
			t.Fatal(have, err)
		}
	}
	exec(`ALTER TABLE devices ADD COLUMN color TEXT; CREATE TABLE more (id TEXT) STRICT; PRAGMA user_version=1000`)
	exec(`INSERT INTO devices(id, name, token, created, last_used) VALUES('a', 'b', x'00', 1, 1)`)
}
