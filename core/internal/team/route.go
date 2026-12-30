package team

import (
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// Delivery is what a message does to its recipient.
type Delivery string

const (
	Direct  Delivery = "direct" // Interrupts waiting, and continues a paused agent.
	Notice  Delivery = "notice" // Waits until the recipient can take it.
	ToHuman Delivery = "human"  // Only stored in the conversation.
)

// Recipient is whom a message reaches, and how.
type Recipient struct {
	Subject
	Delivery Delivery
}

// Route answers whether one may write to the other. People write to the Manager
// and to members, the Manager to members, a member to people, the Manager and its
// own subagents, and a subagent only to its parent. Everybody else does not exist
// for the sender. The Manager and members can also leave a note for themselves.
func Route(tx *store.Tx, from Subject, to string) (Recipient, error) {
	none := problem.NotFound.Errorf("there is no recipient %q", to)
	var row Subject
	var err error
	switch {
	case to == "":
		return Recipient{}, none
	case from.Role == Subagent:
		if to != "parent" {
			return Recipient{}, none
		}
		row, err = Find(tx, from.Parent)
	case to == "self" && from.Agent != "":
		row = from
	case to == string(Human) && from.Agent != "":
		return Recipient{Subject{Role: Human, Project: from.Project}, ToHuman}, nil
	case to == string(Manager) && (from.Role == Human || from.Role == Member):
		row, err = subject(tx.QueryRow(subjects+`WHERE m.project=? AND m.role='manager' AND a.parent IS NULL`, from.Project))
	case from.Role == Human || from.Role == Manager:
		row, err = subject(tx.QueryRow(subjects+`WHERE m.project=? AND m.id=? AND a.parent IS NULL`, from.Project, to))
		if err == nil && from.Role == Manager && row.Role == Manager {
			return Recipient{}, none
		}
	case from.Role == Member:
		row, err = subject(tx.QueryRow(subjects+`WHERE a.parent=? AND (a.id=? OR a.name=?)`, from.Agent, to, to))
	default:
		return Recipient{}, problem.Denied.Errorf("the sender is unknown")
	}
	if kind, _ := problem.Of(err); kind == problem.NotFound {
		return Recipient{}, none
	}
	r := Recipient{row, Direct}
	if from.Agent != "" && from.Agent == row.Agent || from.Role == Subagent || from.Role == Member && row.Role == Manager {
		r.Delivery = Notice
	}
	return r, err
}
