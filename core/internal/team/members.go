package team

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// Family is a member with its subagents.
type Family struct {
	Subject   // Its first agent.
	Choice    accounts.Choice
	Revision  int64
	Creator   Role // Human or Manager.
	Created   time.Time
	Updated   time.Time // Its name, choice or archive, or with a new subagent.
	Topic     time.Time // Since when it is a topic of the owner. Zero if it is none.
	Subagents []Subject // The oldest first.
}

// Agents returns the first agent and the subagents.
func (f Family) Agents() []id.Agent {
	all := []id.Agent{f.Agent}
	for _, s := range f.Subagents {
		all = append(all, s.Agent)
	}
	return all
}

// Members returns the Manager of a project and then all members, the oldest first.
func Members(tx *store.Tx, p id.Project) ([]Family, error) {
	return families(tx, p, "")
}

// FindMember returns one member, or the Manager, of a project.
func FindMember(tx *store.Tx, p id.Project, m id.Member) (Family, error) {
	all, err := families(tx, p, m)
	if err == nil && (m == "" || len(all) == 0) {
		err = problem.NotFound.Errorf("there is no such member")
	}
	if err != nil {
		return Family{}, err
	}
	return all[0], nil
}

// families returns the member m, or all if it is empty.
func families(tx *store.Tx, p id.Project, m id.Member) ([]Family, error) {
	rows, err := tx.Query(`SELECT CASE WHEN a.parent IS NULL THEN m.role ELSE 'subagent' END, m.project, m.id, a.id, coalesce(a.parent, ''),
 CASE WHEN a.parent IS NULL THEN m.name ELSE coalesce(a.name, '') END, m.machine, a.cwd, a.archived OR m.archived,
 m.account, a.model, a.reasoning, a.persistent, m.revision, m.creator, m.created, m.updated, coalesce(m.topic_since, 0) FROM agents a JOIN members m ON m.id = a.member
 WHERE m.project=? AND (?='' OR m.id=?) ORDER BY m.role <> 'manager', m.created, m.id, a.parent IS NOT NULL, a.created, a.id`, p, m, m)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Family
	for rows.Next() {
		var x Family
		var created, updated, topic int64
		s := &x.Subject
		if err := rows.Scan(&s.Role, &s.Project, &s.Member, &s.Agent, &s.Parent, &s.Name, &s.Machine, &s.Cwd, &s.Archived,
			&x.Choice.Account, &x.Choice.Model, &x.Choice.Reasoning, &x.Choice.Persistent, &x.Revision, &x.Creator, &created, &updated, &topic); err != nil {
			return nil, err
		}
		if s.Role == Subagent {
			first := &all[len(all)-1] // Its member comes before it.
			first.Subagents = append(first.Subagents, *s)
			continue
		}
		x.Created, x.Updated = time.UnixMilli(created).UTC(), time.UnixMilli(updated).UTC()
		if topic > 0 {
			x.Topic = time.UnixMilli(topic).UTC()
		}
		all = append(all, x)
	}
	return all, rows.Err()
}

// MemberRevision changes with the name of a member and with the choices of its agents.
func MemberRevision(tx *store.Tx, m id.Member) (revision int64, err error) {
	err = tx.QueryRow(`SELECT revision FROM members WHERE id=?`, m).Scan(&revision)
	return revision, err
}

// Revision changes with the grants of a project. Compare it after slow work.
func Revision(tx *store.Tx, p id.Project) (int64, error) { return projectRevision(tx, p) }

// Rename gives a member another name. Two members can have the same one.
func (s *Service) Rename(tx *store.Tx, m id.Member, name string) error {
	if !validName(name) {
		return errName
	}
	if _, err := tx.Exec(`UPDATE members SET name=?, revision=revision+1 WHERE id=?`, strings.TrimSpace(name), m); err != nil {
		return err
	}
	return s.touch(tx, "", m)
}

// DeleteMember removes a member for good, with everything that is stored for its
// agents. The Manager lives as long as the project.
func (s *Service) DeleteMember(tx *store.Tx, who Subject) error {
	if who.Role != Member {
		return problem.Denied.Errorf("only members can be deleted")
	}
	if _, err := tx.Exec(`DELETE FROM members WHERE id=?`, who.Member); err != nil {
		return err
	}
	data, err := json.Marshal(map[string]string{"name": who.Name})
	if err != nil {
		return err
	}
	return errors.Join(
		s.log.Record(tx, events.Event{Project: who.Project, Member: who.Member, Type: events.MemberDeleted, Data: data}),
		s.log.Touch(tx, events.Project, string(who.Project)),
		s.log.TouchMember(tx, who.Project, who.Member),
	)
}
