package team

import (
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

//go:embed schema
var files embed.FS

var Schema = store.Schema{Module: "team", Files: files}

// Service changes the team. Reading needs only a transaction.
type Service struct{ log *events.Log }

func New(log *events.Log) *Service { return &Service{log} }

type NewProject struct {
	ManagerPlace id.Place
	Places       *[]id.Place
	Folder       string
	ID           id.Project // When a Machine was reserved for this project in the same transaction.
	Size         string
	Avatar       Avatar
	Name         string
	Timezone     string // Empty is that of the owner.
	Grants       accounts.Grants
	Manager      NewMember
}

type NewMember struct {
	Name         string
	Machine      id.Machine
	Choice       accounts.Choice
	Instructions string // Added before those of the role.
	Cwd          string // Empty is the home directory.
}

type NewSubagent struct {
	Name         string
	Choice       accounts.Choice // Without a model, the choice of the parent.
	Instructions string
	Cwd          string // Empty is that of the parent.
}

// CreateProject creates a project with its Manager.
func (s *Service) CreateProject(tx *store.Tx, n NewProject) (Subject, error) {
	zone, err := projectZone(tx, n.Timezone)
	if err != nil {
		return Subject{}, err
	}
	if !validName(n.Name) {
		return Subject{}, errName
	}
	p := n.ID
	if p == "" {
		p = id.New[id.Project]()
	}
	if n.Size == "" {
		n.Size = "small"
	}
	if _, err := tx.Exec(`INSERT INTO projects(id, name, timezone, size, gradient, avatar, picture, created)
 VALUES(?, ?, ?, ?, ?, ?, ?, ?)`, p, strings.TrimSpace(n.Name), zone, n.Size, n.Avatar.Gradient, n.Avatar.Version, n.Avatar.PNG, now()); err != nil {
		return Subject{}, err
	}
	if n.Places != nil {
		if err := setPlaces(tx, p, *n.Places); err != nil {
			return Subject{}, err
		}
	}
	if err := insertGrants(tx, p, n.Grants); err != nil {
		return Subject{}, err
	}
	if n.Manager.Name == "" {
		n.Manager.Name = "Manager"
	}
	return s.insertMember(tx, p, Manager, Human, n.Manager)
}

// CreateMember adds a member. By is who asked for it: the owner or the Manager.
func (s *Service) CreateMember(tx *store.Tx, by Subject, n NewMember) (Subject, error) {
	if by.Role != Human && by.Role != Manager {
		return Subject{}, problem.Denied.Errorf("only the owner and the Manager can add members")
	}
	return s.insertMember(tx, by.Project, Member, by.Role, n)
}

var errName = problem.Invalid.Errorf("a name needs 1 to 256 characters")

func validName(name string) bool {
	return validText(name) && strings.TrimSpace(name) != "" && len(name) <= 256
}

func validText(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }

func now() int64 { return time.Now().UnixMilli() }

func (s *Service) insertMember(tx *store.Tx, p id.Project, role, by Role, n NewMember) (Subject, error) {
	if !validName(n.Name) {
		return Subject{}, errName
	}
	if n.Machine == "" || n.Choice.Account == "" {
		return Subject{}, problem.Invalid.Errorf("a member needs a Machine and an account")
	}
	if _, err := accounts.Get(tx, n.Choice.Account); err != nil {
		return Subject{}, err
	}
	m := id.New[id.Member]()
	if _, err := tx.Exec(`INSERT INTO members(id, project, role, name, creator, machine, account, created) VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
		m, p, role, strings.TrimSpace(n.Name), by, n.Machine, n.Choice.Account, now()); err != nil {
		return Subject{}, err
	}
	data, err := json.Marshal(map[string]string{"name": strings.TrimSpace(n.Name), "creator": string(by)})
	if err != nil {
		return Subject{}, err
	}
	err = errors.Join(
		s.log.Record(tx, events.Event{Project: p, Member: m, Type: events.MemberCreated, Data: data}),
		s.log.Touch(tx, events.Project, string(p)),
		s.touch(tx, p, m),
	)
	if err != nil {
		return Subject{}, err
	}
	return insertAgent(tx, m, "", "", n.Choice, n.Instructions, n.Cwd)
}

// CreateSubagent adds a subagent of a member. It shares the account and Machine.
func (s *Service) CreateSubagent(tx *store.Tx, parent Subject, n NewSubagent) (Subject, error) {
	if parent.Role != Member || parent.Archived {
		return Subject{}, problem.Denied.Errorf("only a member can have subagents")
	}
	if n.Name != "" && !validSubagent(n.Name) {
		return Subject{}, errSubagentName
	}
	have, _, _, err := Assignment(tx, parent.Agent)
	if err != nil {
		return Subject{}, err
	}
	if n.Choice.Model == "" {
		n.Choice = have
	}
	if n.Choice.Account != have.Account {
		return Subject{}, problem.Denied.Errorf("a subagent shares the account of its parent")
	}
	if n.Cwd == "" {
		n.Cwd = parent.Cwd
	}
	if err := s.touch(tx, parent.Project, parent.Member); err != nil {
		return Subject{}, err
	}
	return insertAgent(tx, parent.Member, parent.Agent, n.Name, n.Choice, n.Instructions, n.Cwd)
}

func (s *Service) touch(tx *store.Tx, p id.Project, m id.Member) error {
	if p == "" {
		err := tx.QueryRow(`UPDATE members SET updated=? WHERE id=? RETURNING project`, now(), m).Scan(&p)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	} else if _, err := tx.Exec(`UPDATE members SET updated=? WHERE id=?`, now(), m); err != nil {
		return err
	}
	return s.log.TouchMember(tx, p, m)
}

var errSubagentName = problem.Invalid.Errorf("use a unique name starting with a letter, up to 64 letters, digits, - and _; not ag-…, parent, human, manager or self")

// Others use these words for somebody else.
func validSubagent(name string) bool {
	switch strings.ToLower(name) {
	case "parent", "human", "manager", "self":
		return false
	}
	return subagentName.MatchString(name) && !strings.HasPrefix(name, "ag-")
}

var subagentName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,63}$`)

func validDirectory(cwd string) bool {
	return validText(cwd) && (cwd == "" || cwd == "~" || strings.HasPrefix(cwd, "/") || strings.HasPrefix(cwd, "~/"))
}

func insertAgent(tx *store.Tx, m id.Member, parent id.Agent, name string, c accounts.Choice, instructions, cwd string) (Subject, error) {
	if c.Model == "" {
		return Subject{}, problem.Invalid.Errorf("an agent needs a model")
	}
	if !validText(instructions) || !validDirectory(cwd) {
		return Subject{}, problem.Invalid.Errorf("the working directory must be absolute or start with ~/")
	}
	a := id.New[id.Agent]()
	r, err := tx.Exec(`INSERT INTO agents(id, member, parent, name, model, reasoning, persistent, instructions, cwd, created)
 VALUES(?, ?, nullif(?, ''), nullif(?, ''), ?, ?, ?, ?, ?, ?) ON CONFLICT(member, name) DO NOTHING`,
		a, m, parent, name, c.Model, c.Reasoning, c.Persistent, instructions, cwd, now())
	if err != nil {
		return Subject{}, err
	}
	if n, err := r.RowsAffected(); err != nil {
		return Subject{}, err
	} else if n == 0 {
		return Subject{}, problem.Conflict.Errorf("the member already has a subagent %s", name)
	}
	return Find(tx, a)
}
