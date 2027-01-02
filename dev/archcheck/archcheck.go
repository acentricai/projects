// Package archcheck finds code that breaks the architecture. It runs as a test
// in every pull request. docs/architecture.md, section 3, explains the rules.
package archcheck

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const repository = "github.com/acentricai/projects/"

type checker struct {
	root     string
	tables   map[string]string // Table to the module that creates it.
	problems []string
	used     map[string]bool // The imports of modules, as "from to".
}

// Check returns one line per problem in the repository at root.
func Check(root string) ([]string, error) {
	c, err := check(root)
	if err != nil {
		return nil, err
	}
	return c.problems, nil
}

// Unused returns what the table of modules allows and nobody needs.
func Unused(root string) ([]string, error) {
	c, err := check(root)
	if err != nil {
		return nil, err
	}
	var out []string
	for name, m := range modules {
		for _, to := range strings.Fields(m.uses) {
			if to != "*" && !c.used[name+" "+to] {
				out = append(out, name+" doesn't import "+to)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

func check(root string) (*checker, error) {
	c := &checker{root: root, tables: map[string]string{}, used: map[string]bool{}}
	if err := c.findTables(); err != nil {
		return nil, err
	}
	c.docs()
	err := filepath.WalkDir(root, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		if d.IsDir() {
			if rel != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		switch {
		case strings.HasSuffix(rel, ".sql"):
			return c.schema(filepath.ToSlash(rel))
		case strings.HasSuffix(rel, ".go") && !strings.HasSuffix(rel, "_test.go"):
			return c.source(filepath.ToSlash(rel))
		}
		return nil
	})
	slices.Sort(c.problems)
	return c, err
}

func (c *checker) bad(where, format string, args ...any) {
	c.problems = append(c.problems, where+": "+fmt.Sprintf(format, args...))
}

// moduleOf returns the module of a file or package, such as "provider", and its
// package below core/internal, such as "provider/codex".
func moduleOf(p string) (name, pkg string, ok bool) {
	pkg, ok = strings.CutPrefix(p, "core/internal/")
	name, _, _ = strings.Cut(pkg, "/")
	return name, pkg, ok
}

// Every module is in the table and says what it is for.
func (c *checker) docs() {
	dirs, _ := os.ReadDir(filepath.Join(c.root, "core/internal"))
	for _, d := range dirs {
		where := "core/internal/" + d.Name()
		if _, ok := modules[d.Name()]; !ok {
			c.bad(where, "is not in the module table of dev/archcheck")
			continue
		}
		text, err := os.ReadFile(filepath.Join(c.root, where, "doc.go"))
		if err != nil {
			c.bad(where, "has no doc.go")
			continue
		}
		for _, part := range []string{"\n// Does: ", "\n// Owns: ", "\n// Not here: "} {
			if !strings.Contains(string(text), part) {
				c.bad(where+"/doc.go", "has no line starting with %q", strings.TrimSpace(part))
			}
		}
	}
}

func (c *checker) source(file string) error {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filepath.Join(c.root, file), nil, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	at := func(n ast.Node) string { return fmt.Sprintf("%s:%d", file, fset.Position(n.Pos()).Line) }
	for _, i := range f.Imports {
		target, _ := strconv.Unquote(i.Path.Value)
		c.imports(at(i), path.Dir(file), target)
	}
	name, _, ok := moduleOf(file)
	if !ok {
		return nil
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING {
			text, _ := strconv.Unquote(l.Value)
			for _, t := range tablesInText(text) {
				if owner := c.tables[t]; owner != "" && owner != name {
					c.bad(at(l), "uses the table %s of %s", t, owner)
				}
			}
		}
		return true
	})
	if name == "workflows" {
		c.workflows(f, at)
	}
	return nil
}

func (c *checker) imports(where, from, target string) {
	if target == "modernc.org/sqlite" && strings.HasPrefix(from, "core/") && from != "core/internal/store" {
		c.bad(where, "only store opens the database")
	}
	target, ok := strings.CutPrefix(target, repository)
	if !ok {
		return
	}
	helper := strings.HasSuffix(from, "test") || strings.HasPrefix(from, "core/internal/provider/scripted")
	to, pkg, internal := moduleOf(target)
	if (strings.HasSuffix(target, "test") || slices.Contains(testOnly, pkg)) && !helper && from != "core/cmd/core-dev" {
		c.bad(where, "%s is only for tests and core-dev", target)
		return
	}
	if name, _, ok := moduleOf(from); ok {
		if internal && to == name || from == contractSuite && pkg == "fault/faulttest" {
			return
		}
		switch {
		case within(target, "internal/link"):
			pkg = "link"
		case !internal:
			pkg = target
		}
		c.used[name+" "+pkg] = true
		if !modules[name].mayUse(pkg) {
			c.bad(where, "%s may not import %s", name, target)
		}
		return
	}
	for _, p := range programs {
		if !within(from, p.part) {
			continue
		}
		if !slices.ContainsFunc(append(strings.Fields(p.uses), p.part), func(u string) bool { return within(target, u) }) {
			c.bad(where, "%s may not import %s", p.part, target)
		}
		return
	}
	c.bad(where, "%s is not a known part of the repository", from)
}

func within(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }

// workflows may only combine other modules.
func (c *checker) workflows(f *ast.File, at func(ast.Node) string) {
	for _, d := range f.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.VAR {
			c.bad(at(g), "workflows has a package variable")
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.GoStmt:
			c.bad(at(n), "workflows starts a goroutine")
		case *ast.SelectorExpr:
			if n.Sel.Name == "Exec" || n.Sel.Name == "Query" || n.Sel.Name == "QueryRow" {
				c.bad(at(n), "workflows uses SQL")
			}
		}
		return true
	})
}

var (
	creates = regexp.MustCompile(`(?i)\bCREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?(\w+)`)
	// Text that starts like a statement is SQL in any case. Elsewhere, as in a
	// part of a statement, only keywords in capitals count, so that prose for
	// agents such as "read from members" is not mistaken for it.
	statement = regexp.MustCompile(`(?is)^\s*(select\s.*\bfrom\b|insert\s+(or\s+\w+\s+)?into\b|replace\s+into\b|update\s+(or\s+\w+\s+)?\w+\s+set\b|delete\s+from\b|create\s+(temp\w*\s+)?(unique\s+)?(table|index|trigger|view)\b|with\s+(recursive\s+)?\w+.*\bas\s*\()`)
	anyCase   = regexp.MustCompile(`(?i)` + uses)
	capitals  = regexp.MustCompile(uses)
	alias     = regexp.MustCompile(`^\s*(\w+)`)
	comments  = regexp.MustCompile(`(?m)--.*$`)
)

// ON names the table of a trigger or an index. In a join it names a column, which
// does no harm, because the join has named the table already.
const uses = `\b(?:FROM|JOIN|INTO|UPDATE|TABLE|REFERENCES|ON)\s+(?:OR\s+\w+\s+|IF\s+(?:NOT\s+)?EXISTS\s+)?((?:\w+(?:\s+\w+){0,2}\s*,\s*)*\w+)`

// tablesInText is tablesIn for a string in Go code, which may not be SQL at all.
func tablesInText(text string) []string {
	if statement.MatchString(text) {
		return tablesIn(anyCase, text)
	}
	return tablesIn(capitals, text)
}

// tablesIn returns the names that some SQL uses as tables. They are not
// always tables, because it does not understand SQL.
func tablesIn(pattern *regexp.Regexp, text string) (names []string) {
	for _, m := range pattern.FindAllStringSubmatch(comments.ReplaceAllString(text, ""), -1) {
		for _, part := range strings.Split(m[1], ",") {
			if a := alias.FindStringSubmatch(part); a != nil {
				names = append(names, strings.ToLower(a[1]))
			}
		}
	}
	return names
}

func (c *checker) findTables() error {
	files, err := filepath.Glob(filepath.Join(c.root, "core/internal/*/schema/*.sql"))
	if err != nil {
		return err
	}
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(c.root, file)
		name, _, _ := moduleOf(filepath.ToSlash(rel))
		for _, m := range creates.FindAllStringSubmatch(comments.ReplaceAllString(string(text), ""), -1) {
			t := strings.ToLower(m[1])
			if other, ok := c.tables[t]; ok && other != name {
				c.bad(rel, "creates the table %s, which %s has too", t, other)
			}
			c.tables[t] = name
		}
	}
	return nil
}

var references = regexp.MustCompile(`(?i)\bREFERENCES\s+(\w+)`)

var (
	// A semicolon in a comment or a string ends no statement.
	noise = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/|'(?:''|[^'])*'`)
	// A trigger or a view stays in the database. The rest of a schema file runs once.
	// A trigger ends with an END of its own, which the END of a CASE is not.
	stays = regexp.MustCompile(`(?is)\bCREATE\s+(?:TEMP\w*\s+)?(?:TRIGGER\b.*?;\s*END|VIEW\b[^;]*)\s*;`)
	// Everything but reading and new rows.
	alters = regexp.MustCompile(`(?i)\b(?:UPDATE|UPDATE\s+OR\s+\w+|REPLACE\s+INTO|DELETE\s+FROM|(?:DROP|ALTER)\s+TABLE(?:\s+IF\s+EXISTS)?|INDEX\s+\w+\s+ON)\s+(\w+)`)
)

// A schema may refer to tables of a module it may use. When existing data moves, a file
// may also read them and add rows to them. That runs once, in the transaction of the
// upgrade, where no Go code of that module could.
func (c *checker) schema(file string) error {
	name, pkg, ok := moduleOf(file)
	if !ok {
		return nil
	}
	if path.Dir(pkg) != name+"/schema" {
		c.bad(file, "schema files belong in core/internal/%s/schema", name)
	}
	data, err := os.ReadFile(filepath.Join(c.root, file))
	if err != nil {
		return err
	}
	text := noise.ReplaceAllString(string(data), " ")
	for _, m := range references.FindAllStringSubmatch(text, -1) {
		if owner := c.tables[strings.ToLower(m[1])]; owner != "" && owner != name && !modules[name].mayUse(owner) {
			c.bad(file, "refers to the table %s of %s, which %s may not use", m[1], owner, name)
		}
	}
	text = references.ReplaceAllString(text, "")
	once := stays.ReplaceAllString(text, "")
	never := tablesIn(anyCase, strings.Join(stays.FindAllString(text, -1), "\n"))
	for _, m := range alters.FindAllStringSubmatch(once, -1) {
		never = append(never, strings.ToLower(m[1]))
	}
	for _, t := range slices.Concat(never, tablesIn(anyCase, once)) {
		if owner := c.tables[t]; owner != "" && owner != name && (slices.Contains(never, t) || !modules[name].mayUse(owner)) {
			c.bad(file, "uses the table %s of %s", t, owner)
		}
	}
	return nil
}
