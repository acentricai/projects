package team

import (
	"database/sql"
	"errors"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// Caller is who asks for something. Only the code that received the request can
// make one, never the request itself. The zero value is refused everywhere.
type Caller struct {
	project id.Project
	agent   id.Agent
}

// Owner is the owner of this Core, working in a project.
func Owner(p id.Project) Caller { return Caller{project: p} }

// Agent is an agent that Core itself runs, or whose running command was recognized.
func Agent(a id.Agent) Caller { return Caller{agent: a} }

type Role string

const (
	Human    Role = "human"
	Manager  Role = "manager"
	Member   Role = "member"
	Subagent Role = "subagent"
)

// Subject is a caller or a recipient with its place in the project. The owner
// has only a role and a project.
type Subject struct {
	Role     Role
	Project  id.Project
	Member   id.Member
	Agent    id.Agent
	Parent   id.Agent // Only of a subagent.
	Name     string   // Of the subagent, otherwise of the member.
	Machine  id.Machine
	Cwd      string
	Archived bool // The agent, or the member with all its agents.
}

// Address is how others in the project write to the subject.
func (s Subject) Address() string {
	switch s.Role {
	case Human, Manager:
		return string(s.Role)
	case Member:
		return string(s.Member)
	}
	return string(s.Agent)
}

// AddressFor is how a recipient knows the subject. A subagent has a parent, not
// the member behind it.
func (s Subject) AddressFor(to Subject) string {
	switch {
	case s.Agent != "" && s.Agent == to.Agent:
		return "self"
	case s.Agent != "" && s.Agent == to.Parent:
		return "parent"
	}
	return s.Address()
}

// Resolve says who a caller is now.
func Resolve(tx *store.Tx, c Caller) (Subject, error) {
	switch {
	case c.agent != "":
		return Find(tx, c.agent)
	case c.project != "":
		if _, err := projectRevision(tx, c.project); err != nil {
			return Subject{}, err
		}
		return Subject{Role: Human, Project: c.project}, nil
	}
	return Subject{}, problem.Denied.Errorf("the caller is unknown")
}

const subjects = `SELECT CASE WHEN a.parent IS NULL THEN m.role ELSE 'subagent' END, m.project, m.id, a.id, coalesce(a.parent, ''),
 CASE WHEN a.parent IS NULL THEN m.name ELSE coalesce(a.name, '') END, m.machine, a.cwd, a.archived OR m.archived FROM agents a JOIN members m ON m.id = a.member `

func subject(row interface{ Scan(...any) error }) (Subject, error) {
	var s Subject
	err := row.Scan(&s.Role, &s.Project, &s.Member, &s.Agent, &s.Parent, &s.Name, &s.Machine, &s.Cwd, &s.Archived)
	if errors.Is(err, sql.ErrNoRows) {
		err = problem.NotFound.Errorf("there is no such agent")
	}
	return s, err
}

// Find returns an agent.
func Find(tx *store.Tx, a id.Agent) (Subject, error) {
	return subject(tx.QueryRow(subjects+`WHERE a.id=?`, a))
}
