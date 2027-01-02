package team

import (
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// Assignment returns what an agent should use next, what its project allows, and
// a number that changes with either. Compare the number again after slow work.
func Assignment(tx *store.Tx, a id.Agent) (accounts.Choice, accounts.Grants, int64, error) {
	c, p, revision, err := agentChoice(tx, a)
	if err != nil {
		return accounts.Choice{}, nil, 0, err
	}
	g, err := Grants(tx, p)
	return c, g, revision, err
}

// AgentChoice returns what an agent should use next and its assignment revision,
// without scanning or unmarshaling project grants.
func AgentChoice(tx *store.Tx, a id.Agent) (accounts.Choice, int64, error) {
	c, _, revision, err := agentChoice(tx, a)
	return c, revision, err
}

func agentChoice(tx *store.Tx, a id.Agent) (c accounts.Choice, p id.Project, revision int64, err error) {
	err = tx.QueryRow(`SELECT m.account, a.model, a.reasoning, a.persistent, m.project, a.revision + p.revision
 FROM agents a JOIN members m ON m.id = a.member JOIN projects p ON p.id = m.project WHERE a.id=?`, a).
		Scan(&c.Account, &c.Model, &c.Reasoning, &c.Persistent, &p, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		err = problem.NotFound.Errorf("there is no such agent")
	}
	if err != nil {
		return accounts.Choice{}, "", 0, err
	}
	return c, p, revision, nil
}

// Grants returns the models that a project may use.
func Grants(tx *store.Tx, p id.Project) (accounts.Grants, error) {
	rows, err := tx.Query(`SELECT account, model, limits FROM grants WHERE project=?`, p)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := accounts.Grants{}
	for rows.Next() {
		var account id.Account
		var model, limits string
		if err := rows.Scan(&account, &model, &limits); err != nil {
			return nil, err
		}
		g := new(accounts.ModelGrant)
		if err := json.Unmarshal([]byte(limits), g); err != nil {
			return nil, err
		}
		if all[account] == nil {
			all[account] = map[string]*accounts.ModelGrant{}
		}
		all[account][model] = g
	}
	return all, rows.Err()
}

func insertGrants(tx *store.Tx, p id.Project, all accounts.Grants) error {
	if err := all.Validate(); err != nil {
		return err
	}
	for account, models := range all {
		if _, err := accounts.Get(tx, account); err != nil {
			return err
		}
		for model, g := range models {
			if g == nil {
				continue
			}
			limits, err := json.Marshal(g)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO grants(project, account, model, limits) VALUES(?, ?, ?, ?)`, p, account, model, string(limits)); err != nil {
				return err
			}
		}
	}
	return nil
}

func projectRevision(tx *store.Tx, p id.Project) (n int64, err error) {
	err = tx.QueryRow(`SELECT revision FROM projects WHERE id=?`, p).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		err = problem.NotFound.Errorf("there is no such project")
	}
	return n, err
}

// SetGrants replaces what a project may use. Tell loop in the same transaction,
// because a running turn may no longer be allowed.
func (s *Service) SetGrants(tx *store.Tx, p id.Project, g accounts.Grants) error {
	if _, err := projectRevision(tx, p); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM grants WHERE project=?`, p); err != nil {
		return err
	}
	if err := insertGrants(tx, p, g); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE projects SET revision=revision+1 WHERE id=?`, p); err != nil {
		return err
	}
	return s.log.Touch(tx, events.Project, string(p))
}

// Agents returns all agents of a project.
func Agents(tx *store.Tx, p id.Project) ([]id.Agent, error) {
	return ids(tx.Query(`SELECT a.id FROM agents a JOIN members m ON m.id = a.member WHERE m.project=? ORDER BY a.created, a.id`, p))
}

// Active returns those of the given agents that are not archived.
// AgentStates returns whether each existing agent is active (neither it nor its
// member is archived). Missing agents are omitted from the map.
func AgentStates(tx *store.Tx, given []id.Agent) (map[id.Agent]bool, error) {
	if len(given) == 0 {
		return map[id.Agent]bool{}, nil
	}
	list, err := json.Marshal(given)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(`SELECT a.id, a.archived=0 AND m.archived=0 FROM json_each(?) given JOIN agents a ON a.id = given.value JOIN members m ON m.id = a.member`, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[id.Agent]bool, len(given))
	for rows.Next() {
		var a id.Agent
		var active bool
		if err := rows.Scan(&a, &active); err != nil {
			return nil, err
		}
		out[a] = active
	}
	return out, rows.Err()
}

func Active(tx *store.Tx, given []id.Agent) ([]id.Agent, error) {
	list, err := json.Marshal(given)
	if err != nil {
		return nil, err
	}
	return ids(tx.Query(`SELECT a.id FROM json_each(?) given JOIN agents a ON a.id = given.value JOIN members m ON m.id = a.member
 WHERE a.archived=0 AND m.archived=0 ORDER BY given.key`, string(list)))
}

func ids(rows *sql.Rows, err error) (out []id.Agent, _ error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var a id.Agent
		if err := rows.Scan(&a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// SetArchived archives or reopens an agent. The first agent of a member stands
// for the member with all its agents. Stop running turns in the same transaction. An
// archived member is no topic any more, and reopening it alone does not change that.
func (s *Service) SetArchived(tx *store.Tx, a id.Agent, archived bool) error {
	who, err := Find(tx, a)
	if err != nil {
		return err
	}
	if who.Role == Subagent {
		_, err = tx.Exec(`UPDATE agents SET archived=? WHERE id=?`, archived, a)
	} else {
		_, err = tx.Exec(`UPDATE members SET archived=? WHERE id=?`, archived, who.Member)
		if err == nil && who.Archived != archived {
			err = s.DropTopic(tx, who)
		}
	}
	if err != nil {
		return err
	}
	return s.touch(tx, who.Project, who.Member)
}
