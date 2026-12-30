package resources

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"strings"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func valid(spec Spec, token string) bool {
	if !namePattern.MatchString(spec.Name) || !validText(spec.Description, 4096, true) || !spec.Endpoint.valid() || !validToken(token) {
		return false
	}
	// These fields can be displayed on Machines. Do not copy a credential
	// from a write-only field into public metadata.
	return token == "" || (!strings.Contains(spec.Name, token) && !strings.Contains(spec.Description, token) && !strings.Contains(spec.Endpoint.URL, token))
}

func free(tx *store.Tx, r Resource) error {
	var taken bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM resources WHERE project=? AND name=? AND id<>?)`, r.ProjectID, r.Name, r.ID).Scan(&taken); err != nil {
		return err
	}
	if taken {
		return ErrConflict
	}
	return nil
}

// Register checks both sides of discovery. Only the owner API supplies a
// request key and chooses Manager rights. Agent commands are not retried.
func (a Access) Register(ctx context.Context, key string, spec Spec, token string, rights *Rights) (Resource, error) {
	if !valid(spec, token) {
		return Resource{}, ErrInvalid
	}
	var who team.Subject
	var req store.Request
	var result Resource
	var replay bool
	var initial Rights
	r := Resource{Spec: spec, Ref: Ref{ID: id.New[id.Resource](), Revision: 1}}
	prepare := func(tx *store.Tx) error {
		current, err := a.check(tx)
		if err != nil {
			return err
		}
		if who.Project != "" && (who.Project != current.Project || who.Agent != current.Agent || who.Role != current.Role) {
			return ErrDenied
		}
		who = current
		r.ProjectID = who.Project
		switch who.Role {
		case team.Human:
			if rights != nil {
				initial = *rights
			}
			data, err := json.Marshal(struct {
				Spec   Spec
				Token  string
				Rights *Rights
			}{spec, token, rights})
			if err != nil {
				return err
			}
			req = store.Request{Scope: string(who.Project), Actor: "human", Operation: "resource.register", Key: key, Digest: sha256.Sum256(data)}
			saved, found, err := store.Replay(tx, req)
			if err != nil {
				return err
			}
			if found {
				replay = true
				result, err = detail(tx, who, id.Resource(saved), "")
				return err
			}
		case team.Manager:
			if rights != nil {
				return ErrDenied
			}
			initial = Rights{Use: true, Delegate: true}
		default:
			return ErrDenied
		}
		return free(tx, r)
	}
	if err := a.s.db.Read(ctx, prepare); err != nil || replay {
		return result, err
	}
	if err := a.s.discover(ctx, &r, requestAuth{token, who.Role == team.Human}); err != nil {
		return Resource{}, err
	}
	data, err := json.Marshal(r.Tools)
	if err != nil {
		return Resource{}, err
	}
	err = a.s.db.Write(ctx, func(tx *store.Tx) error {
		if err := prepare(tx); err != nil || replay {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO resources(id,project,name,description,endpoint,bearer,tools,managed_by,delegate) VALUES(?,?,?,?,?,?,?,?,?)`, r.ID, r.ProjectID, r.Name, r.Description, r.Endpoint.URL, token, string(data), who.Role, initial.Delegate); err != nil {
			return err
		}
		if initial.Use {
			mgr, err := team.Primary(tx, who.Project, "")
			if err != nil {
				return err
			}
			if err = changeGrant(tx, r.ID, mgr.Member, true); err != nil {
				return err
			}
		}
		if who.Role == team.Human {
			if err := store.Save(tx, req, string(r.ID)); err != nil {
				return err
			}
		}
		result, err = detail(tx, who, r.ID, "")
		if err != nil {
			return err
		}
		return a.s.log.Touch(tx, events.Project, string(who.Project))
	})
	return result, err
}

type Edits struct{ Name, Description, URL, BearerToken *string }

// checkEdit returns the endpoint policy and token from the same snapshot.
func (a Access) checkEdit(tx *store.Tx, ref Ref) (team.Subject, requestAuth, error) {
	var auth requestAuth
	who, err := a.check(tx)
	if err != nil {
		return who, auth, err
	}
	if who.Project != ref.ProjectID || (who.Role != team.Human && who.Role != team.Manager) {
		return who, auth, ErrDenied
	}
	var rev int64
	if err := tx.QueryRow(`SELECT revision, bearer, managed_by='human' FROM resources WHERE project=? AND id=?`, who.Project, ref.ID).Scan(&rev, &auth.token, &auth.ownerEndpoint); err != nil {
		return who, auth, missing(err)
	}
	if who.Role != team.Human && auth.ownerEndpoint {
		return who, auth, ErrDenied
	}
	if rev != ref.Revision {
		return who, auth, ErrConflict
	}
	return who, auth, nil
}

func (a Access) Update(ctx context.Context, ref Ref, edits Edits) (Resource, error) {
	if edits == (Edits{}) {
		return Resource{}, ErrInvalid
	}
	return a.replace(ctx, ref, edits, false)
}

func (a Access) Refresh(ctx context.Context, ref Ref) (Resource, error) {
	return a.replace(ctx, ref, Edits{}, true)
}

func (a Access) replace(ctx context.Context, ref Ref, e Edits, refresh bool) (Resource, error) {
	var who team.Subject
	var auth requestAuth
	var r Resource
	err := a.s.db.Read(ctx, func(tx *store.Tx) error {
		var err error
		who, auth, err = a.checkEdit(tx, ref)
		if err != nil {
			return err
		}
		r, err = detail(tx, who, ref.ID, "")
		return err
	})
	if err != nil {
		return Resource{}, err
	}
	if e.Name != nil {
		r.Name = *e.Name
	}
	if e.Description != nil {
		r.Description = *e.Description
	}
	moved := e.URL != nil && *e.URL != r.Endpoint.URL
	if moved {
		if auth.token != "" && e.BearerToken == nil {
			return Resource{}, ErrInvalid
		}
		r.Endpoint.URL = *e.URL
	}
	if e.BearerToken != nil {
		auth.token = *e.BearerToken
	}
	if !valid(r.Spec, auth.token) {
		return Resource{}, ErrInvalid
	}
	if moved || e.BearerToken != nil {
		if moved {
			auth.ownerEndpoint = who.Role == team.Human
		}
		r.Policy.ManagedBy = who.Role
		refresh = true
	}
	if refresh {
		if err := a.s.discover(ctx, &r, auth); err != nil {
			return Resource{}, err
		}
	}
	data, err := json.Marshal(r.Tools)
	if err != nil {
		return Resource{}, err
	}
	var next Resource
	err = a.s.db.Write(ctx, func(tx *store.Tx) error {
		current, _, err := a.checkEdit(tx, ref)
		if err != nil {
			return err
		}
		if current.Agent != who.Agent {
			return ErrDenied
		}
		if err = free(tx, r); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE resources SET revision=revision+1,name=?,description=?,endpoint=?,bearer=?,managed_by=?,tools=? WHERE id=?`, r.Name, r.Description, r.Endpoint.URL, auth.token, r.Policy.ManagedBy, string(data), r.ID)
		if err != nil {
			return err
		}
		next, err = detail(tx, who, r.ID, "")
		if err != nil {
			return err
		}
		return a.s.log.Touch(tx, events.Project, string(who.Project))
	})
	return next, err
}

func (a Access) Delete(ctx context.Context, ref Ref) error {
	return a.s.db.Write(ctx, func(tx *store.Tx) error {
		if _, _, err := a.checkEdit(tx, ref); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM resources WHERE id=?`, ref.ID); err != nil {
			return err
		}
		return a.s.log.Touch(tx, events.Project, string(ref.ProjectID))
	})
}
