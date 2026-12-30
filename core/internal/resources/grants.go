package resources

import (
	"context"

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

func canGrant(tx *store.Tx, who team.Subject, rid id.Resource) error {
	if who.Archived || (who.Role != team.Human && who.Role != team.Manager) {
		return ErrDenied
	}
	var found id.Resource
	return missing(tx.QueryRow(`SELECT id FROM resources WHERE id=? AND project=?`, rid, who.Project).Scan(&found))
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
		if err := canGrant(tx, who, rid); err != nil {
			return nil, err
		}
		ids = append(ids, rid)
	}
	return ids, nil
}

// InitialGrants checks again with a freshly resolved caller in the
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
		if err := canGrant(tx, who, rid); err != nil {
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
		_, err := tx.Exec(`INSERT INTO resource_grants(resource,member,grant_id) VALUES(?,?,?) ON CONFLICT(resource,member) DO NOTHING`, rid, member, id.New[id.ResourceGrant]())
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
		if err = canGrant(tx, who, rid); err != nil {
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
