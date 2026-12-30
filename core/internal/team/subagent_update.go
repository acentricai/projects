package team

import (
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// EditChild changes only the name and working directory of a subagent. Nil
// means leave it alone. The unique constraint includes archived siblings.
func (s *Service) EditChild(tx *store.Tx, child Subject, name, cwd *string) error {
	if child.Role != Subagent {
		return problem.Invalid.Errorf("expected a subagent")
	}
	if name != nil && !validSubagent(*name) {
		return errSubagentName
	}
	if cwd != nil && !validDirectory(*cwd) {
		return problem.Invalid.Errorf("the working directory must be absolute or start with ~/")
	}
	result, err := tx.Exec(`UPDATE OR IGNORE agents SET name=coalesce(?,name), cwd=coalesce(?,cwd), revision=revision+1
 WHERE id=? AND parent=?`, name, cwd, child.Agent, child.Parent)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return problem.Conflict.Errorf("the member already has a subagent of that name")
	}
	return s.touch(tx, child.Project, child.Member)
}
