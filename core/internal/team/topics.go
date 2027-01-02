package team

import (
	"slices"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// A topic is a member that the owner works with directly. Screens list the topics, the
// oldest first. It changes nothing about the member itself, so the column updated stays.

// AddTopic makes a member a topic. One that is a topic already keeps its place.
func (s *Service) AddTopic(tx *store.Tx, who Subject, since time.Time) error {
	if who.Role != Member {
		return problem.Denied.Errorf("only members can be topics")
	}
	if who.Archived {
		return problem.Conflict.Errorf("%s is archived", who.Member)
	}
	r, err := tx.Exec(`UPDATE members SET topic_since=? WHERE id=? AND topic_since IS NULL`, since.UnixMilli(), who.Member)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 0 {
		return err
	}
	return s.log.TouchMember(tx, who.Project, who.Member)
}

// DropTopic says that a member is no topic, or not any more.
func (s *Service) DropTopic(tx *store.Tx, who Subject) error {
	var was bool
	if err := tx.QueryRow(`SELECT topic_since IS NOT NULL FROM members WHERE id=?`, who.Member).Scan(&was); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE members SET topic_since=NULL, topic_dropped=? WHERE id=?`, now(), who.Member); err != nil || !was {
		return err
	}
	return s.log.TouchMember(tx, who.Project, who.Member)
}

// TopicState is what is stored about a member. A release without topics may have archived
// the member since, or passed on messages.
type TopicState struct {
	Subject
	Topic   bool
	Dropped time.Time // Messages until then do not count.
}

// TopicStates returns the state of every member, but not of the Managers.
func TopicStates(tx *store.Tx) (all []TopicState, err error) {
	rows, err := tx.Query(`SELECT m.project, m.id, a.id, m.archived, m.topic_since IS NOT NULL, m.topic_dropped
 FROM members m JOIN agents a ON a.member=m.id AND a.parent IS NULL WHERE m.role='member'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		st := TopicState{Subject: Subject{Role: Member}}
		var dropped int64
		if err := rows.Scan(&st.Project, &st.Member, &st.Agent, &st.Archived, &st.Topic, &dropped); err != nil {
			return nil, err
		}
		st.Dropped = time.UnixMilli(dropped)
		all = append(all, st)
	}
	return all, rows.Err()
}

// maxTopics keeps the instructions of a Manager short. The owner decides how many
// topics there are, and tools member list has all of them.
const maxTopics = 30

type topic struct {
	ID   id.Member `json:"id"`
	Name string    `json:"name"`
}

// newestTopics returns the topics that a Manager is told about, in the order in which the
// owner sees them, and how many older ones are missing.
func newestTopics(tx *store.Tx, p id.Project) (all []topic, more int, err error) {
	rows, err := tx.Query(`SELECT id, name, count(*) OVER () FROM members WHERE project=? AND topic_since>0 ORDER BY topic_since DESC, id DESC LIMIT ?`, p, maxTopics)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	all = []topic{}
	total := 0
	for rows.Next() {
		var t topic
		if err := rows.Scan(&t.ID, &t.Name, &total); err != nil {
			return nil, 0, err
		}
		all = append(all, t)
	}
	slices.Reverse(all)
	return all, total - len(all), rows.Err()
}
