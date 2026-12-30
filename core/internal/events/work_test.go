package events

import (
	"slices"
	"testing"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
)

func TestWork(t *testing.T) {
	db, log := open(t)
	set := func(member id.Member, source string, working bool) {
		t.Helper()
		check(t, db.Write(t.Context(), func(tx *store.Tx) error { return log.SetWork(tx, "pr-1", member, source, working) }))
	}
	set("mb-1", "command:1", false) // Never started.
	set("mb-1", "loop:a", true)
	set("mb-1", "loop:a", true)
	set("mb-2", "loop:c", true)
	set("mb-1", "command:1", true)
	set("mb-1", "loop:a", false)
	set("mb-1", "loop:a", false)
	set("mb-1", "loop:b", true)
	set("mb-1", "command:1", false)
	set("mb-1", "loop:b", false)
	set("mb-1", "loop:b", false)
	set("mb-1", "loop:a", true)
	var got []string
	check(t, db.Read(t.Context(), func(tx *store.Tx) error {
		all, err := log.Journal(tx, "pr-1", 0, 100)
		for _, e := range all {
			got = append(got, string(e.Member)+" "+string(e.Type))
		}
		return err
	}))
	if want := []string{"mb-1 member.working", "mb-2 member.working", "mb-1 member.idle", "mb-1 member.working"}; !slices.Equal(got, want) {
		t.Fatal(got)
	}
	if err := db.Write(t.Context(), func(tx *store.Tx) error { return log.SetWork(tx, "pr-1", "", "loop:a", true) }); err == nil {
		t.Error("accepted work of nobody")
	}
}
