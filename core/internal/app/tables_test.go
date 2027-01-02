package app

import (
	"slices"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
)

// A project will be able to move to another Core with all that belongs to it. So
// each table says here whose its rows are: "core", or the column that leads to the
// project, and the table that the column names. See "A project can move" in
// docs/architecture.md.
var belongs = map[string]string{
	"accounts":        "core",
	"changes":         "core", // For screens. Another Core announces everything anew.
	"devices":         "core", // Browsers that may use this Core.
	"github":          "core",
	"hosts":           "core",
	"install_links":   "core",
	"owner":           "core",
	"pairing_keys":    "core",
	"places":          "core",
	"receipts":        "core",
	"removed_devices": "core",
	"schema_files":    "core",

	"projects":        "id projects",
	"agents":          "member members",
	"archives":        "agent agents",
	"attachments":     "project projects",
	"automations":     "project projects",
	"boundaries":      "position transcript",
	"command_numbers": "agent agents",
	"commands":        "agent agents",
	"deliveries":      "agent agents",
	"exposures":       "machine machines",
	"firings":         "automation automations",
	"grants":          "project projects",
	"inputs":          "agent agents",
	"journal":         "project projects",
	"loops":           "agent agents",
	"machines":        "project projects",
	"members":         "project projects",
	"message_numbers": "project projects",
	"messages":        "project projects",
	"outages":         "project projects",
	"previews":        "project projects",
	"reads":           "member members",
	"repairs":         "run turns",
	"resource_grants": "member members",
	"resources":       "project projects",
	"revocations":     "resource resources",
	"sessions":        "project projects",
	"templates":       "project projects",
	"transcript":      "agent agents",
	"triggers":        "automation automations",
	"turns":           "agent agents",
	"usage":           "project projects",
	"waits":           "agent agents",
	"work":            "project projects",
}

// These count over all projects, but only for their order or to read on from
// somewhere. So another Core can give them out anew. What people and agents use as a
// reference counts per project, like messages, or per agent, like commands.
var onlyOrder = []string{"exposures", "firings", "inputs", "journal", "projects", "transcript", "turns"}

func TestProjectsCanMove(t *testing.T) {
	db := storetest.Open(t, schemas...)
	query := func(q string, args ...any) (rows [][]string) {
		t.Helper()
		if err := db.Read(t.Context(), func(tx *store.Tx) error {
			r, err := tx.Query(q, args...)
			if err != nil {
				return err
			}
			defer r.Close()
			for r.Next() {
				row := make([]string, 3)
				if err := r.Scan(&row[0], &row[1], &row[2]); err != nil {
					return err
				}
				rows = append(rows, row)
			}
			return r.Err()
		}); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	types := map[string]string{}
	for _, c := range query(`SELECT m.name, c.name, c.type FROM sqlite_master m JOIN pragma_table_info(m.name) c WHERE m.type='table'`) {
		types[c[0]+"."+c[1]] = c[2]
	}
	tables := query(`SELECT name, sql LIKE '%AUTOINCREMENT%', '' FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if len(tables) != len(belongs) {
		t.Errorf("the list has %d tables, and the database %d", len(belongs), len(tables))
	}
	core := func(table string) bool { return belongs[table] == "core" }
	for _, row := range tables {
		table := row[0]
		if core(table) {
			continue
		}
		column, next, ok := strings.Cut(belongs[table], " ")
		if !ok {
			t.Errorf("say in core/internal/app/tables_test.go whether %s belongs to a project or to Core", table)
			continue
		}
		if types[table+"."+column] == "" {
			t.Errorf("%s has no column %s", table, column)
		}
		for step := 0; next != "projects"; step++ {
			if _, next, ok = strings.Cut(belongs[next], " "); !ok || step == len(belongs) {
				t.Errorf("%s does not lead to a project", table)
				break
			}
		}
		if row[1] == "1" != slices.Contains(onlyOrder, table) {
			t.Errorf("the rows of %s count over all projects: %s. If people or agents use the number, count per project. Otherwise list the table in onlyOrder", table, row[1])
		}
	}
	for _, r := range query(`SELECT m.name, f."table", coalesce(f."to", '') FROM sqlite_master m JOIN pragma_foreign_key_list(m.name) f WHERE m.type='table'`) {
		if core(r[0]) != core(r[1]) && types[r[1]+"."+r[2]] != "TEXT" {
			t.Errorf("%s refers to %s by a number, which means something only on this Core. Use the ID", r[0], r[1])
		}
		if core(r[0]) && !core(r[1]) {
			t.Errorf("%s belongs to Core and refers to %s of a project", r[0], r[1])
		}
	}
}
