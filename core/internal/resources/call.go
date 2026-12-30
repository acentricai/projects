package resources

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// A command can supply an explicitly empty stream (different from nil).
type Input struct {
	Tool  string
	Args  []string
	Stdin []byte
}

func (in Input) valid() bool {
	if len(in.Stdin) > maxData || !namePattern.MatchString(in.Tool) {
		return false
	}
	for _, arg := range in.Args {
		if !utf8.ValidString(arg) || strings.ContainsRune(arg, 0) {
			return false
		}
	}
	return true
}

type prepared struct {
	ref      Ref
	auth     requestAuth
	endpoint Endpoint
	message  call
}

// Check the revision and the specific grant, never just membership. Recheck
// the authenticated invocation after connecting, before sending headers.
func (a Access) admit(tx *store.Tx, ref Ref) (team.Subject, error) {
	who, err := a.check(tx)
	if err != nil {
		return who, err
	}
	if who.Project != ref.ProjectID || who.Agent != ref.agent {
		return who, ErrMissing
	}
	var rev int64
	var grant string
	err = tx.QueryRow(`SELECT r.revision,coalesce(g.grant_id,'') FROM resources r LEFT JOIN resource_grants g ON g.resource=r.id AND g.member=? WHERE r.project=? AND r.id=?`, who.Member, who.Project, ref.ID).Scan(&rev, &grant)
	if err != nil {
		return who, missing(err)
	}
	if grant == "" || grant != ref.grant {
		return who, ErrMissing
	}
	if rev != ref.Revision {
		return who, ErrConflict
	}
	return who, nil
}

func (a Access) prepare(tx *store.Tx, ref Ref, in Input) (prepared, error) {
	who, err := a.admit(tx, ref)
	if err != nil {
		return prepared{}, err
	}
	var p prepared
	var data []byte
	err = tx.QueryRow(`SELECT endpoint,bearer,managed_by='human',tools FROM resources WHERE id=?`, ref.ID).Scan(&p.endpoint.URL, &p.auth.token, &p.auth.ownerEndpoint, &data)
	if err != nil {
		return p, missing(err)
	}
	var tools []Tool
	if json.Unmarshal(data, &tools) != nil {
		return p, ErrResponse
	}
	i := slices.IndexFunc(tools, func(t Tool) bool { return t.Name == in.Tool })
	if i < 0 {
		return p, ErrMissing
	}
	if in.Stdin != nil && !tools[i].Stdin {
		return p, ErrInvalid
	}
	p.ref = ref
	if in.Args == nil {
		in.Args = []string{}
	}
	p.message = call{ID: string(id.New[id.ResourceCall]()), ResourceID: ref.ID, Caller: caller{who.Project, who.Member, who.Agent, who.Role}, GrantID: ref.grant, Tool: in.Tool, Args: in.Args}
	if in.Stdin != nil {
		if utf8.Valid(in.Stdin) && bytes.IndexByte(in.Stdin, 0) < 0 {
			p.message.Stdin = new(string(in.Stdin))
		} else {
			p.message.StdinBase64 = in.Stdin
		}
	}
	return p, nil
}

func (a Access) dispatch(ctx context.Context, p prepared) (Result, error) {
	confirm := func(ctx context.Context) error {
		return a.s.db.Read(ctx, func(tx *store.Tx) error {
			who, err := a.admit(tx, p.ref)
			if err != nil {
				return err
			}
			if who.Member != p.message.Caller.MemberID || who.Role != p.message.Caller.Role {
				return ErrMissing
			}
			return nil
		})
	}
	var res result
	if err := a.s.request(ctx, p.endpoint, p.auth, "call", p.message, &res, confirm); err != nil {
		return Result{}, err
	}
	out, err := res.decode()
	if token := []byte(p.auth.token); len(token) > 0 && (bytes.Contains(out.Stdout, token) || bytes.Contains(out.Stderr, token)) {
		return Result{}, ErrResponse
	}
	return out, err
}

// Invoke handles one non-replayed Host request. The ref comes from Lookup
// while expanding the dynamic command and may already have gone stale.
func (a Access) Invoke(ctx context.Context, ref Ref, in Input) (Result, error) {
	if ref.agent == "" {
		return Result{}, ErrDenied
	}
	if !in.valid() {
		return Result{}, ErrInvalid
	}
	var p prepared
	err := a.s.db.Read(ctx, func(tx *store.Tx) (err error) {
		p, err = a.prepare(tx, ref, in)
		return err
	})
	if err != nil {
		return Result{}, err
	}
	return a.dispatch(ctx, p)
}
