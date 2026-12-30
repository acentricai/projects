package team

import (
	"testing"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

func TestManagerMachine(t *testing.T) {
	f := newFamily(t)
	check(t, f.db.Read(t.Context(), func(tx *store.Tx) error {
		for _, s := range []Subject{f.manager, f.otherManager} {
			if m, cwd, err := ManagerMachine(tx, s.Project); err != nil || m != s.Machine || cwd != "~/repo" {
				t.Error(m, cwd, err)
			}
		}
		_, _, err := ManagerMachine(tx, id.New[id.Project]())
		want(t, err, problem.NotFound)
		return nil
	}))
}
