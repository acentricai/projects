package archcheck

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

const manifest = "dev/archcheck/schemas.sha256"

func TestSchemas(t *testing.T) {
	if err := checkSchemas(os.DirFS("../..")); err != nil {
		t.Fatal(err)
	}
}

// The manifest must match the files exactly. dev/check.sh also compares the
// files to the base branch, so replacing both a file and its hash cannot pass.
func checkSchemas(repo fs.FS) error {
	list, err := fs.ReadFile(repo, manifest)
	if err != nil {
		return fmt.Errorf("restore the list of released schemas: %w", err)
	}
	pinned := map[string]string{}
	for line := range strings.Lines(string(list)) {
		sum, file, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "  ")
		if !ok || sum == "" || file == "" || pinned[file] != "" {
			return fmt.Errorf("%s: use one sha256sum line per schema file, got %q", manifest, line)
		}
		pinned[file] = sum
	}
	for _, pattern := range []string{"core/internal/*/schema/*.sql", "gateway/internal/state/schema/*.sql"} {
		files, err := fs.Glob(repo, pattern)
		if err != nil {
			return err
		}
		// Both loaders apply files once in filename order. Gateway stores
		// just the count, so even inserting a file in a gap is unsafe.
		count := map[string]int{}
		for _, file := range files {
			dir := path.Dir(file)
			count[dir]++
			if next := fmt.Sprintf("%s/%03d.sql", dir, count[dir]); file != next {
				return fmt.Errorf("%s: keep the original files and number them in order; expected %s", file, next)
			}
			data, err := fs.ReadFile(repo, file)
			if err != nil {
				return err
			}
			if pinned[file] == "" {
				return fmt.Errorf("%s: restore the original entry or register a new file with sha256sum %s >> %s", file, file, manifest)
			}
			if pinned[file] != fmt.Sprintf("%x", sha256.Sum256(data)) {
				return fmt.Errorf("%s: the checksum changed; restore the original file and add the next numbered file instead", file)
			}
			delete(pinned, file)
			if err := additive(string(data)); err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
		}
	}
	for file := range pinned {
		return fmt.Errorf("%s: restore the missing schema file and add the next numbered file instead", file)
	}
	return nil
}

// Catch common rollback hazards, not every possible SQL change. A new table
// may have required columns; an old writer won't know about a new column.
var (
	quotedSQL   = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/|'(?:''|[^'])*'|"(?:""|[^"])*"|\[[^\]]*\]|` + "`[^`]*`")
	destructive = regexp.MustCompile(`\b(DROP|RENAME)\b`)
	required    = regexp.MustCompile(`\bNOT\s+NULL\b`)
	hasDefault  = regexp.MustCompile(`\bDEFAULT\b`)
	nullDefault = regexp.MustCompile(`\bDEFAULT\s*\(*\s*NULL\b`)
)

func additive(text string) error {
	text = quotedSQL.ReplaceAllStringFunc(text, func(s string) string {
		if strings.HasPrefix(s, "--") || strings.HasPrefix(s, "/*") {
			return " "
		}
		return " value "
	})
	for stmt := range strings.SplitSeq(strings.ToUpper(text), ";") {
		if op := destructive.FindString(stmt); op != "" {
			return fmt.Errorf("%s breaks rollback; add a new table, index or column instead", op)
		}
		if strings.HasPrefix(strings.TrimSpace(stmt), "ALTER") && required.MatchString(stmt) &&
			(!hasDefault.MatchString(stmt) || nullDefault.MatchString(stmt)) {
			return fmt.Errorf("give the new NOT NULL column a non-null default so the previous release can still insert rows")
		}
	}
	return nil
}

func TestSchemaRules(t *testing.T) {
	const core, gateway = "core/internal/team/schema/001.sql", "gateway/internal/state/schema/001.sql"
	const next = "gateway/internal/state/schema/002.sql"
	const table = "CREATE TABLE a (name TEXT NOT NULL);"
	for _, c := range []struct{ file, sql, want string }{
		{next, "ALTER TABLE a ADD COLUMN b TEXT NOT NULL DEFAULT 'drop; rename';", ""},
		{next, "-- DROP\nALTER TABLE a ADD COLUMN b TEXT;", ""},
		{next, "alter table a add b text not /* default */ null;", "default"},
		{next, "ALTER TABLE a ADD COLUMN is_default INTEGER NOT NULL;", "default"},
		{next, "alter table a add b text not null default null;", "default"},
		{next, "CREATE INDEX i ON a(name); drop table a;", "DROP"},
		{next, "ALTER TABLE a ReName TO b;", "RENAME"},
		{"gateway/internal/state/schema/003.sql", table, "expected"},
		{core, table + "\n", "checksum"},
		{gateway, "", "missing"},
		{"core/internal/team/schema/002.sql", table, "sha256sum"},
	} {
		repo := fstest.MapFS{}
		var sums strings.Builder
		add := func(name, sql string) {
			repo[name] = &fstest.MapFile{Data: []byte(sql)}
			fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256([]byte(sql)), name)
		}
		add(core, table)
		add(gateway, table)
		switch c.file {
		case next:
			add(next, c.sql)
		case gateway:
			delete(repo, gateway)
		default:
			repo[c.file] = &fstest.MapFile{Data: []byte(c.sql)}
		}
		repo[manifest] = &fstest.MapFile{Data: []byte(sums.String())}
		err := checkSchemas(repo)
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %q: got %v, want %q", c.file, c.sql, err, c.want)
		}
	}
}
