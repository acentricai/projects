// Package storetest opens a real database for the tests of a module.
package storetest

import (
	"fmt"
	"io/fs"
	"os"
	"testing"
	"testing/fstest"

	"github.com/acentricai/projects/core/internal/store"
)

// Dir returns a temporary directory that only this user can read, as the store
// requires. t.TempDir depends on the umask.
func Dir(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Open returns an empty database with the given schemas, and closes it after the
// test. To open it again, use store.Open with Dir.
func Open(t testing.TB, schemas ...store.Schema) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), Dir(t), schemas...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// Until returns the schema as it was when a module had only this many files, to fill
// a database with rows from before a change.
func Until(t testing.TB, s store.Schema, files int) store.Schema {
	t.Helper()
	old := fstest.MapFS{}
	for i := range files {
		name := fmt.Sprintf("schema/%03d.sql", i+1)
		text, err := fs.ReadFile(s.Files, name)
		if err != nil {
			t.Fatal(err)
		}
		old[name] = &fstest.MapFile{Data: text}
	}
	return store.Schema{Module: s.Module, Files: old}
}
