package team

import (
	"time"

	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// A topic is a member that the owner works with directly. Screens list the topics, the
// oldest first. It changes nothing about the member itself.

// AddTopic makes a member a topic. One that is a topic already keeps its place.
func (s *Service) AddTopic(tx *store.Tx, who Subject, since time.Time) error {
	if who.Role != Member {
		return problem.Denied.Errorf("only members can be topics")
	}
	if who.Archived {
		return problem.Conflict.Errorf("%s is archived", who.Member)
	}
	return s.topic(tx, who, `UPDATE members SET topic_since=? WHERE id=? AND coalesce(topic_since, 0)=0`, since.UnixMilli())
}

// DropTopic says that a member is no topic, or not any more.
func (s *Service) DropTopic(tx *store.Tx, who Subject) error {
	return s.topic(tx, who, `UPDATE members SET topic_since=? WHERE id=? AND topic_since IS NOT 0`, 0)
}

// topic leaves the column updated alone, because the member has done nothing.
func (s *Service) topic(tx *store.Tx, who Subject, update string, since int64) error {
	r, err := tx.Exec(update, since, who.Member)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 0 {
		return err
	}
	return s.log.TouchMember(tx, who.Project, who.Member)
}

// Undecided returns the members of which it is not known yet whether they are topics,
// because a release without topics has created them.
func Undecided(tx *store.Tx) (all []Subject, err error) {
	rows, err := tx.Query(subjects + `WHERE m.topic_since IS NULL AND m.role='member' AND a.parent IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		who, err := subject(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, who)
	}
	return all, rows.Err()
}
