package team

import (
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

func TestSubagentNames(t *testing.T) {
	f := newFamily(t)
	check(t, f.write(t, func(tx *store.Tx) error {
		for _, name := range []string{"Parent", "hUMAN", "maNager", "self", "ag-abc", "~", "two words", "9name", strings.Repeat("a", 65)} {
			_, err := f.s.CreateSubagent(tx, f.member, NewSubagent{Name: name})
			want(t, err, problem.Invalid)
		}
		for _, ref := range []string{"helper", string(f.helper.Agent)} {
			got, err := Child(tx, f.member, ref)
			check(t, err)
			if got != f.helper {
				t.Fatal(got)
			}
			_, err = Child(tx, f.second, ref)
			want(t, err, problem.NotFound)
		}
		check(t, f.s.SetArchived(tx, f.helper.Agent, true))
		for range 2 {
			unnamed, err := f.s.CreateSubagent(tx, f.member, NewSubagent{})
			check(t, err)
			if unnamed.Name != "" {
				t.Fatal("inherited parent name", unnamed)
			}
			found, err := Child(tx, f.member, string(unnamed.Agent))
			check(t, err)
			if found != unnamed {
				t.Fatal(found)
			}
			want(t, f.s.EditChild(tx, unnamed, new("helper"), new("/other")), problem.Conflict)
			got, err := Find(tx, unnamed.Agent)
			check(t, err)
			if got != unnamed {
				t.Fatal("collision changed existing fields", got)
			}
		}
		check(t, f.s.EditChild(tx, f.helper, new("Beta_2"), new("~/nonexistent")))
		_, err := Child(tx, f.member, "helper")
		want(t, err, problem.NotFound)
		archived, err := Children(tx, f.member, "", true)
		check(t, err)
		if len(archived) != 1 || archived[0].Name != "Beta_2" || archived[0].Agent != f.helper.Agent || archived[0].Cwd != "~/nonexistent" {
			t.Fatal(archived)
		}
		live, err := Children(tx, f.member, "", false)
		check(t, err)
		if len(live) != 2 {
			t.Fatal(live)
		}
		return nil
	}))
}
