package resources

import (
	"context"
	"crypto/rand"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func checkMember(tx *store.Tx, p id.Project, m id.Member) error {
	primary, err := team.Primary(tx, p, m)
	if err != nil {
		return err
	}
	if primary.Role != team.Member {
		return ErrMissing
	}
	return nil
}

func canDelegate(tx *store.Tx, who team.Subject, rid id.Resource) error {
	if who.Archived || (who.Role != team.Human && who.Role != team.Manager) {
		return ErrDenied
	}
	var delegate bool
	if err := tx.QueryRow(`SELECT delegate FROM resources WHERE id=? AND project=?`, rid, who.Project).Scan(&delegate); err != nil {
		return missing(err)
	}
	if who.Role == team.Manager && !delegate {
		return ErrDenied
	}
	return nil
}

// PrepareGrants is called after checking the member creation receipt and before
// reserving a Machine. Pin IDs so a reused name cannot redirect the grants.
func PrepareGrants(tx *store.Tx, who team.Subject, names []string) ([]id.Resource, error) {
	seen := map[string]bool{}
	var ids []id.Resource
	for _, name := range names {
		if !namePattern.MatchString(name) || seen[name] {
			return nil, ErrInvalid
		}
		seen[name] = true
		var rid id.Resource
		if err := tx.QueryRow(`SELECT id FROM resources WHERE project=? AND name=?`, who.Project, name).Scan(&rid); err != nil {
			return nil, missing(err)
		}
		if err := canDelegate(tx, who, rid); err != nil {
			return nil, err
		}
		ids = append(ids, rid)
	}
	return ids, nil
}

// InitialGrants rechecks delegation with a freshly resolved caller in the
// transaction publishing the member. Never call it on a replay.
func InitialGrants(tx *store.Tx, who team.Subject, member id.Member, ids []id.Resource) error {
	if len(ids) == 0 {
		return nil
	}
	if err := checkMember(tx, who.Project, member); err != nil {
		return err
	}
	seen := map[id.Resource]bool{}
	for _, rid := range ids {
		if seen[rid] {
			return ErrInvalid
		}
		seen[rid] = true
		if err := canDelegate(tx, who, rid); err != nil {
			return err
		}
		if err := changeGrant(tx, rid, member, true); err != nil {
			return err
		}
	}
	return nil
}

func changeGrant(tx *store.Tx, rid id.Resource, member id.Member, grant bool) error {
	if grant {
		_, err := tx.Exec(`INSERT INTO resource_grants(resource,member,grant_id) VALUES(?,?,?) ON CONFLICT(resource,member) DO NOTHING`, rid, member, "rg-"+rand.Text())
		return err
	}
	_, err := tx.Exec(`DELETE FROM resource_grants WHERE resource=? AND member=?`, rid, member)
	return err
}

func (a Access) SetMember(ctx context.Context, m id.Member, rid id.Resource, grant bool) error {
	return a.s.db.Write(ctx, func(tx *store.Tx) error {
		who, err := a.check(tx)
		if err != nil {
			return err
		}
		if err = canDelegate(tx, who, rid); err != nil {
			return err
		}
		if err = checkMember(tx, who.Project, m); err != nil {
			return err
		}
		if !grant {
			tx.AfterCommit(a.s.WakeDelivery)
		}
		return changeGrant(tx, rid, m, grant)
	})
}

func (a Access) SetManager(ctx context.Context, rid id.Resource, rights Rights) error {
	return a.s.db.Write(ctx, func(tx *store.Tx) error {
		who, err := a.check(tx)
		if err != nil {
			return err
		}
		if who.Role != team.Human {
			return ErrDenied
		}
		mgr, err := team.Primary(tx, who.Project, "")
		if err != nil {
			return err
		}
		if err = tx.QueryRow(`UPDATE resources SET delegate=? WHERE project=? AND id=? RETURNING id`, rights.Delegate, who.Project, rid).Scan(&rid); err != nil {
			return missing(err)
		}
		if !rights.Use {
			tx.AfterCommit(a.s.WakeDelivery)
		}
		return changeGrant(tx, rid, mgr.Member, rights.Use)
	})
}
