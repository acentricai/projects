package resources

import (
	"context"
	"crypto/x509"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

//go:embed schema
var files embed.FS
var Schema = store.Schema{Module: "resources", Files: files}

type Service struct {
	db           *store.DB
	log          *events.Log
	ready        func(*store.Tx, id.Project) (bool, error)
	wake         chan struct{}
	roots        *x509.CertPool
	dialExternal func(context.Context, string, string) (net.Conn, error)
}

func New(db *store.DB, log *events.Log, ready func(*store.Tx, id.Project) (bool, error)) *Service {
	return &Service{db: db, log: log, ready: ready, wake: make(chan struct{}, 1), dialExternal: externalDialer().DialContext}
}

// Access resolves the caller anew in every transaction. Only Core constructs
// one. The Host and invocation are authenticated together by tools.Callers.
type Access struct {
	s       *Service
	resolve func(*store.Tx) (team.Subject, error)
}

func (s *Service) Owner(p id.Project) Access {
	return Access{s, func(tx *store.Tx) (team.Subject, error) { return team.Resolve(tx, team.Owner(p)) }}
}

func (s *Service) Agent(resolve func(*store.Tx) (team.Subject, error)) Access {
	return Access{s, func(tx *store.Tx) (team.Subject, error) {
		who, err := resolve(tx)
		if err != nil {
			return who, err
		}
		if who.Archived || who.Agent == "" || who.Member == "" || who.Project == "" || (who.Role != team.Manager && who.Role != team.Member && who.Role != team.Subagent) {
			return team.Subject{}, ErrDenied
		}
		return who, nil
	}}
}

func (a Access) check(tx *store.Tx) (team.Subject, error) {
	who, err := a.resolve(tx)
	if err != nil {
		return who, err
	}
	ready, err := a.s.ready(tx, who.Project)
	if err == nil && !ready {
		err = problem.Busy.Errorf("project is not ready")
	}
	return who, err
}

// Ref pins the revision discovered by the caller. For agent calls it also
// pins the member's grant generation and the agent that looked it up.
type Ref struct {
	ProjectID id.Project
	ID        id.Resource
	Revision  int64
	agent     id.Agent
	grant     string
}

type Spec struct {
	Name, Description string
	Endpoint          Endpoint
}

type Rights struct{ Use, Delegate bool }
type Policy struct {
	ManagedBy team.Role
	Manager   Rights
	Members   []id.Member
	Pending   int
}

type Resource struct {
	Ref
	Spec
	HasBearerToken bool
	Tools          []Tool
	ToolCount      int
	CanUse         bool
	Policy         *Policy
}

type Page struct {
	Ready  bool
	Change int64
	Rows   []Resource
}

type requestAuth struct {
	token         string
	ownerEndpoint bool
}

func missing(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrMissing
	}
	return err
}

// List never loads credentials or catalogs. A member filter does not change
// whose use and delegation rights are shown.
func (a Access) List(ctx context.Context, member id.Member) (page Page, err error) {
	err = a.s.db.Read(ctx, func(tx *store.Tx) error {
		who, err := a.resolve(tx)
		if err != nil {
			return err
		}
		if page.Change, err = a.s.log.Head(tx); err != nil {
			return err
		}
		if page.Ready, err = a.s.ready(tx, who.Project); err != nil || !page.Ready {
			return err
		}
		if member != "" {
			if who.Role != team.Human && who.Role != team.Manager {
				return ErrDenied
			}
			if err = checkMember(tx, who.Project, member); err != nil {
				return err
			}
		}
		page.Rows, err = views(tx, who, member, "", "")
		return err
	})
	return
}

func (a Access) Get(ctx context.Context, rid id.Resource) (Resource, error) {
	if rid == "" {
		return Resource{}, ErrMissing
	}
	return a.get(ctx, rid, "")
}

func (a Access) Lookup(ctx context.Context, name string) (Resource, error) {
	if name == "" {
		return Resource{}, ErrMissing
	}
	return a.get(ctx, "", name)
}

func (a Access) get(ctx context.Context, rid id.Resource, name string) (v Resource, err error) {
	err = a.s.db.Read(ctx, func(tx *store.Tx) error {
		who, err := a.check(tx)
		if err != nil {
			return err
		}
		v, err = detail(tx, who, rid, name)
		return err
	})
	return
}

func detail(tx *store.Tx, who team.Subject, rid id.Resource, name string) (Resource, error) {
	rows, err := views(tx, who, "", rid, name)
	if err != nil {
		return Resource{}, err
	}
	if len(rows) != 1 {
		return Resource{}, ErrMissing
	}
	return rows[0], nil
}

func views(tx *store.Tx, who team.Subject, member id.Member, rid id.Resource, name string) ([]Resource, error) {
	mgr, err := team.Primary(tx, who.Project, "")
	if err != nil {
		return nil, err
	}
	full := rid != "" || name != ""
	admin := who.Role == team.Human || who.Role == team.Manager
	q := `SELECT r.id,r.revision,r.name,r.description,r.endpoint,r.bearer<>'',r.managed_by,r.delegate,
 EXISTS(SELECT 1 FROM resource_grants WHERE resource=r.id AND member=?),coalesce(g.grant_id,''),json_array_length(r.tools),
 CASE WHEN ? THEN r.tools END,(SELECT count(*) FROM revocations WHERE resource=r.id)
 FROM resources r LEFT JOIN resource_grants g ON g.resource=r.id AND g.member=?
 WHERE r.project=? AND (? OR g.grant_id IS NOT NULL)
 AND (?='' OR r.id=?) AND (?='' OR r.name=?)
 AND (?='' OR EXISTS(SELECT 1 FROM resource_grants WHERE resource=r.id AND member=?)) ORDER BY r.name`
	rows, err := tx.Query(q, mgr.Member, full, who.Member, who.Project, admin, rid, rid, name, name, member, member)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Resource
	for rows.Next() {
		var r Resource
		var p Policy
		var data []byte
		r.ProjectID, r.agent = who.Project, who.Agent
		if err := rows.Scan(&r.ID, &r.Revision, &r.Name, &r.Description, &r.Endpoint.URL, &r.HasBearerToken, &p.ManagedBy, &p.Manager.Delegate, &p.Manager.Use, &r.grant, &r.ToolCount, &data, &p.Pending); err != nil {
			return nil, err
		}
		if full && json.Unmarshal(data, &r.Tools) != nil {
			return nil, ErrResponse
		}
		if who.Role != team.Human && (who.Role != team.Manager || p.ManagedBy != team.Manager) {
			r.Endpoint = Endpoint{}
			r.HasBearerToken = false
		}
		if admin {
			r.Policy = &p
		}
		r.CanUse = who.Role == team.Human || r.grant != ""
		out = append(out, r)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if full && admin && len(out) == 1 {
		rows, err := tx.Query(`SELECT member FROM resource_grants WHERE resource=? AND member<>? ORDER BY member`, out[0].ID, mgr.Member)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		p := out[0].Policy
		p.Members = []id.Member{}
		for rows.Next() {
			var m id.Member
			if err := rows.Scan(&m); err != nil {
				return nil, err
			}
			p.Members = append(p.Members, m)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Service) discover(ctx context.Context, r *Resource, auth requestAuth) error {
	token := auth.token
	var c catalog
	if err := s.request(ctx, r.Endpoint, auth, "tools", nil, &c, nil); err != nil {
		return err
	}
	if !c.valid() {
		return ErrResponse
	}
	if token != "" {
		for _, tool := range c.Tools {
			if strings.Contains(tool.Name, token) || strings.Contains(tool.Summary, token) || strings.Contains(tool.Args, token) || strings.Contains(tool.Details, token) {
				return ErrResponse
			}
		}
	}
	slices.SortFunc(c.Tools, func(a, b Tool) int { return strings.Compare(a.Name, b.Name) })
	r.Tools = c.Tools
	r.ToolCount = len(c.Tools)
	return nil
}
