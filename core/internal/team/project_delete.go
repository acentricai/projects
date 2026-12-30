package team

import (
	"errors"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/store"
)

// DeleteProject removes the project and its last member, the Manager. Notify
// both subscriptions so open terminals and previews lose their binding too.
func (s *Service) DeleteProject(tx *store.Tx, p Project) error {
	if _, err := tx.Exec(`DELETE FROM projects WHERE id=?`, p.ID); err != nil {
		return err
	}
	return errors.Join(s.log.TouchMember(tx, p.ID, p.Manager), s.log.Touch(tx, events.Project, string(p.ID)))
}
