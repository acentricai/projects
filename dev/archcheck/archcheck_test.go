package archcheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepository(t *testing.T) {
	problems, err := Check("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}
	unused, err := Unused("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range unused {
		t.Errorf("remove it from the table in modules.go: %s", p)
	}
	for name := range modules {
		if _, err := os.Stat(filepath.Join("../../core/internal", name)); err != nil {
			t.Error("a module of the table does not exist:", err)
		}
	}
}

// example writes a small repository that keeps all rules, plus the given files.
func example(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	all := map[string]string{
		"core/internal/team/schema/001.sql": "CREATE TABLE members (id TEXT);\nCREATE TABLE IF NOT EXISTS agents (member TEXT REFERENCES members(id));",
		"core/internal/loop/schema/001.sql": `CREATE TABLE turns (agent TEXT REFERENCES agents(id) ON DELETE CASCADE);
CREATE INDEX turns_agent ON turns (agent);
CREATE TRIGGER t AFTER UPDATE OF agent, usage ON turns BEGIN UPDATE OR IGNORE turns SET usage=1; END;`,
		"core/internal/loop/loop.go": `package loop
import _ "github.com/acentricai/projects/core/internal/team"
const q = "SELECT usage, members FROM turns t, turns AS u WHERE id IN (SELECT id FROM turns)"
const prose = "Read from members and update agents. Messages from members arrive on their own."
`,
		"core/internal/workflows/workflows.go": `package workflows
import _ "github.com/acentricai/projects/core/internal/team"
func Remove() {}
`,
		"core/internal/loop/loop_test.go":   "package loop\nimport _ \"github.com/acentricai/projects/core/internal/api\"",
		"core/internal/api/api.go":          "package api\nimport _ \"github.com/acentricai/projects/core/internal/loop\"\nimport _ \"github.com/acentricai/projects/core/api\"",
		"core/api/api.go":                   "package api",
		"internal/link/linktest/fake.go":    "package linktest\nimport _ \"github.com/acentricai/projects/internal/link\"",
		"web/node_modules/x/broken/file.go": "not Go",
	}
	for _, m := range []string{"team", "loop", "workflows", "api", "provider", "gateway"} {
		all["core/internal/"+m+"/doc.go"] = "// Package " + m + "\n//\n// Does: a\n// Owns: b\n// Not here: c\npackage " + m
	}
	for name, text := range files {
		if all[name] = text; text == "" {
			delete(all, name)
		}
	}
	for name, text := range all {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func imports(pkg, target string) string {
	return "package " + pkg + "\nimport _ \"github.com/acentricai/projects/" + target + "\""
}

func TestRules(t *testing.T) {
	for _, c := range []struct{ name, file, text, want string }{
		{"nothing wrong", "core/internal/loop/more.go", "package loop", ""},

		{"import upward", "core/internal/team/x.go", imports("team", "core/internal/loop"), "team may not import core/internal/loop"},
		{"import of a sibling", "core/internal/loop/x.go", imports("loop", "core/internal/github"), "loop may not import"},
		{"import of a subpackage", "core/internal/loop/x.go", imports("loop", "core/internal/provider/codex"), "loop may not import"},
		{"adapter behind the back of accounts", "core/internal/tools/x.go", imports("tools", "core/internal/provider/claude"), "tools may not import"},
		{"API types below the API", "core/internal/team/x.go", imports("team", "core/api"), "team may not import core/api"},
		{"modules in Gateway", "core/internal/gateway/x.go", imports("gateway", "core/internal/team"), "gateway may not import"},
		{"Gateway in the API", "core/internal/api/x.go", imports("api", "core/internal/gateway"), "api may not import"},
		{"Core in the Host", "host/x/x.go", imports("x", "core/api"), "host may not import"},
		{"Core in link", "internal/link/x.go", imports("link", "core/api"), "internal/link may not import"},
		{"link subpackage", "core/internal/api/x.go", imports("api", "internal/link/remote"), ""},
		{"link not allowed", "core/internal/team/x.go", imports("team", "internal/link/remote"), "team may not import"},
		{"link fake", "core/internal/api/x.go", imports("api", "internal/link/linktest"), "only for tests"},
		{"test helper in Core", "core/internal/app/x.go", imports("app", "core/internal/fault/faulttest"), "only for tests"},
		{"crash points in the contract suite", contractSuite + "/x.go", imports("adaptertest", "core/internal/fault/faulttest"), ""},
		{"crash points in an adapter", "core/internal/provider/claude/x.go", imports("claude", "core/internal/fault/faulttest"), "only for tests"},
		{"crash points in another helper", "core/internal/provider/othertest/x.go", imports("othertest", "core/internal/fault/faulttest"), "provider may not import"},
		{"another module in the contract suite", contractSuite + "/x.go", imports("adaptertest", "core/internal/team"), "provider may not import"},
		{"scripted provider in Core", "core/internal/app/x.go", imports("app", "core/internal/provider/scripted"), "only for tests"},
		{"second database", "core/internal/team/x.go", "package team\nimport _ \"modernc.org/sqlite\"", "only store opens the database"},
		{"unknown part", "helpers/x.go", imports("helpers", "core/api"), "not a known part"},

		{"foreign table", "core/internal/loop/x.go", "package loop\nconst q = `SELECT name FROM members`", "uses the table members of team"},
		{"foreign table in small letters", "core/internal/loop/x.go", "package loop\nconst q = `select name from members`", "members of team"},
		{"foreign table in a list", "core/internal/loop/x.go", "package loop\nconst q = `SELECT 1 FROM turns t, members m`", "members of team"},
		{"foreign table in a join", "core/internal/loop/x.go", "package loop\nvar q = `SELECT 1 FROM turns` + ` JOIN members ON true`", "members of team"},
		{"foreign update", "core/internal/loop/x.go", "package loop\nfunc f() { g(`UPDATE members SET x=1`) }", "members of team"},
		{"foreign update with a conflict clause", "core/internal/loop/x.go", "package loop\nconst q = `UPDATE OR IGNORE members SET x=? WHERE id=?`", "members of team"},
		{"the same in small letters", "core/internal/loop/x.go", "package loop\nconst q = `update or ignore members set x=?`", "members of team"},
		{"foreign insert with a conflict clause", "core/internal/loop/x.go", "package loop\nconst q = `INSERT OR IGNORE INTO members(id) VALUES(?)`", "members of team"},
		{"move data down once", "core/internal/loop/schema/002.sql", `CREATE TRIGGER local AFTER INSERT ON turns BEGIN SELECT 1; END;
-- Copy the old rows after the lower module has created its table.
INSERT OR IGNORE INTO members(id) SELECT agent FROM turns;
INSERT INTO turns(agent) SELECT id FROM members;`, ""},
		{"migration reads upward", "core/internal/team/schema/002.sql", "INSERT INTO members(id) SELECT agent FROM turns;", "turns of loop"},
		{"migration writes upward", "core/internal/team/schema/002.sql", "UPDATE turns SET agent = NULL;", "turns of loop"},
		{"migration deletes foreign rows", "core/internal/loop/schema/002.sql", "DELETE FROM members;", "members of team"},
		{"migration changes foreign table", "core/internal/loop/schema/002.sql", "ALTER TABLE members ADD COLUMN usage INTEGER;", "members of team"},
		{"foreign view", "core/internal/loop/schema/002.sql", "CREATE VIEW v AS SELECT id FROM members;", "members of team"},
		{"second trigger statement", "core/internal/loop/schema/002.sql", `CREATE TEMP TRIGGER t AFTER INSERT ON turns BEGIN
  SELECT 'text; END;'; /* ; END; */
  INSERT INTO members(id) VALUES(NEW.agent);
END;`, "members of team"},
		{"trigger on a foreign table", "core/internal/loop/schema/002.sql", "CREATE TRIGGER t AFTER DELETE ON members BEGIN DELETE FROM turns; END;", "members of team"},
		{"trigger on foreign columns", "core/internal/loop/schema/002.sql", "CREATE TRIGGER t BEFORE UPDATE OF a, b ON members BEGIN SELECT 1; END;", "members of team"},
		{"trigger in small letters", "core/internal/loop/schema/002.sql", "-- Reacts to members.\ncreate trigger t after insert on members begin select 1; end;", "members of team"},
		{"trigger in Go code", "core/internal/loop/x.go", "package loop\nconst q = `create trigger t after delete on members begin select 1; end`", "members of team"},
		{"foreign insert in a schema", "core/internal/loop/schema/002.sql", "CREATE TRIGGER t AFTER INSERT ON turns BEGIN DELETE FROM members; END;", "members of team"},
		{"trigger with END in a string and a comment", "core/internal/loop/schema/002.sql", "CREATE TEMP TRIGGER t AFTER INSERT ON turns BEGIN\nSELECT 'it''s; END;'; /* ; END; */\nINSERT INTO members(id) VALUES(1);\nEND;", "members of team"},
		{"trigger with a CASE", "core/internal/loop/schema/002.sql", "CREATE TRIGGER t AFTER INSERT ON turns BEGIN SELECT CASE WHEN 1 THEN 2 END; INSERT INTO members(id) VALUES(1); END;", "members of team"},
		{"data moves with a schema", "core/internal/loop/schema/002.sql", "INSERT INTO turns(agent) SELECT id FROM members;\nINSERT INTO members(id) SELECT agent FROM turns;\nUPDATE turns SET agent=(SELECT id FROM members);", ""},
		{"data moves upward", "core/internal/team/schema/002.sql", "INSERT INTO members(id) SELECT agent FROM turns;", "turns of loop"},
		{"a schema changes foreign rows", "core/internal/loop/schema/002.sql", "update members set id=1;", "members of team"},
		{"a schema deletes foreign rows", "core/internal/loop/schema/002.sql", "DELETE FROM members;", "members of team"},
		{"a schema drops a foreign table", "core/internal/loop/schema/002.sql", "DROP TABLE IF EXISTS members;", "members of team"},
		{"index on a foreign table", "core/internal/loop/schema/002.sql", "CREATE INDEX i ON members (id);", "members of team"},
		{"view of a foreign table", "core/internal/loop/schema/002.sql", "CREATE VIEW v AS SELECT id FROM members;", "members of team"},
		{"foreign key upward", "core/internal/team/schema/002.sql", "CREATE TABLE x (turn TEXT REFERENCES turns(id));", "refers to the table turns"},
		{"table created twice", "core/internal/team/schema/002.sql", "CREATE TABLE turns (id TEXT);", "creates the table turns"},
		{"schema in a subpackage", "core/internal/team/x/schema/001.sql", "SELECT 1;", "schema files belong in"},

		{"SQL in workflows", "core/internal/workflows/x.go", "package workflows\nfunc f(tx T) { tx.Exec(q) }", "workflows uses SQL"},
		{"goroutine in workflows", "core/internal/workflows/x.go", "package workflows\nfunc f() { go f() }", "starts a goroutine"},
		{"state in workflows", "core/internal/workflows/x.go", "package workflows\nvar cache = map[string]int{}", "has a package variable"},

		{"no doc.go", "core/internal/loop/doc.go", "", "has no doc.go"},
		{"incomplete doc.go", "core/internal/loop/doc.go", "// Package loop runs agents.\npackage loop", "has no line starting with"},
		{"unknown module", "core/internal/helpers/doc.go", "package helpers", "not in the module table"},
	} {
		t.Run(c.name, func(t *testing.T) {
			problems, err := Check(example(t, map[string]string{c.file: c.text}))
			if err != nil {
				t.Fatal(err)
			}
			all := strings.Join(problems, "\n")
			if c.want == "" && all != "" || !strings.Contains(all, c.want) {
				t.Errorf("want %q, got:\n%s", c.want, all)
			}
		})
	}
}
