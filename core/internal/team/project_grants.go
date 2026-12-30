package team

import (
	"encoding/json"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
)

// ProjectAccess is the saved policy, not the current provider catalog. Inactive
// rules are kept outside the grants table; they confer no rights and do not
// prevent account removal.
type ProjectAccess struct {
	Manager          accounts.Choice
	Grants, Inactive accounts.Grants
	Revision         int64 // Includes the Manager's choice and the grants.
}

func Access(tx *store.Tx, p id.Project) (ProjectAccess, error) {
	manager, err := Primary(tx, p, "")
	if err != nil {
		return ProjectAccess{}, err
	}
	var a ProjectAccess
	a.Manager, a.Grants, a.Revision, err = Assignment(tx, manager.Agent)
	if err != nil {
		return ProjectAccess{}, err
	}
	var data string
	if err = tx.QueryRow(`SELECT inactive FROM projects WHERE id=?`, p).Scan(&data); err != nil {
		return ProjectAccess{}, err
	}
	err = json.Unmarshal([]byte(data), &a.Inactive)
	return a, err
}

// SaveAccess remembers restricted models on revocation and forgets them
// on explicit restoration. A remembered rule must be restored as-is.
func (s *Service) SaveAccess(tx *store.Tx, p id.Project, k id.Account, old ProjectAccess, next accounts.Grants) error {
	saved := old.Inactive[k]
	if saved == nil {
		saved = map[string]*accounts.ModelGrant{}
	}
	for model, g := range old.Grants[k] {
		if next[k][model] == nil && (g.DisablePersistent || len(g.DisabledReasoning) != 0) {
			saved[model] = g
		}
	}
	for model := range next[k] {
		delete(saved, model)
	}
	if len(saved) == 0 {
		delete(old.Inactive, k)
	} else {
		old.Inactive[k] = saved
	}
	data, err := json.Marshal(old.Inactive)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(`UPDATE projects SET inactive=? WHERE id=?`, string(data), p); err != nil {
		return err
	}
	return s.SetGrants(tx, p, next)
}
