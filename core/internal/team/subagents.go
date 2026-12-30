package team

import (
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// Child resolves only a direct child, never a message alias. An archived
// child keeps its name, and may still be inspected, edited or reopened.
func Child(tx *store.Tx, parent Subject, ref string) (Subject, error) {
	if parent.Role != Member || parent.Archived {
		return Subject{}, problem.Denied.Errorf("only active members can manage subagents")
	}
	return subject(tx.QueryRow(subjects+`WHERE a.parent=? AND (a.id=? OR a.name=?)`, parent.Agent, ref, ref))
}

type ChildInfo struct {
	Agent     id.Agent
	Name, Cwd string
	Choice    accounts.Choice
	Archived  bool
	Created   time.Time
}

// Children returns either one child by ID, regardless of archive, or the
// children on one side of the archive gate in creation order.
func Children(tx *store.Tx, parent Subject, only id.Agent, archived bool) ([]ChildInfo, error) {
	if parent.Role != Member || parent.Archived {
		return nil, problem.Denied.Errorf("only active members can manage subagents")
	}
	query := `SELECT a.id, coalesce(a.name, ''), a.cwd, m.account, a.model, a.reasoning, a.persistent, a.archived, a.created
 FROM agents a JOIN members m ON m.id=a.member WHERE a.parent=?`
	var filter any = archived
	if only != "" {
		query += ` AND a.id=?`
		filter = only
	} else {
		query += ` AND a.archived=? ORDER BY a.created, a.id`
	}
	rows, err := tx.Query(query, parent.Agent, filter)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChildInfo
	for rows.Next() {
		var c ChildInfo
		var ms int64
		if err := rows.Scan(&c.Agent, &c.Name, &c.Cwd, &c.Choice.Account, &c.Choice.Model, &c.Choice.Reasoning, &c.Choice.Persistent, &c.Archived, &ms); err != nil {
			return nil, err
		}
		c.Created = time.UnixMilli(ms).UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}
