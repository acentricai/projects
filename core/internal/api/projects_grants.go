package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
)

func ProjectGrants(db *store.DB, ac *accounts.Service, group *team.Service, engine *loop.Service) Handlers {
	return Handlers{
		"GET /v1/projects/{project}/grants": func(w http.ResponseWriter, r *http.Request) {
			var a team.ProjectAccess
			err := db.Read(r.Context(), func(tx *store.Tx) (err error) {
				a, err = team.Access(tx, id.Project(r.PathValue("project")))
				return err
			})
			reply(w, r, grantView(a), err)
		},
		"PUT /v1/projects/{project}/accounts/{account}": func(w http.ResponseWriter, r *http.Request) {
			var in api.EditProjectGrants
			if err := decodeUpTo(w, r, &in, 1<<20); err != nil {
				fail(w, r, err)
				return
			}
			if in.Before == nil || in.Grants == nil {
				fail(w, r, problem.Invalid.Errorf("both before and grants are required"))
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
			defer cancel()
			p, k := id.Project(r.PathValue("project")), id.Account(r.PathValue("account"))
			edit := workflows.GrantEdit{Before: accountGrants(api.Grants{k: in.Before})[k], Next: accountGrants(api.Grants{k: in.Grants})[k]}
			if c := in.Confirmed; c != nil {
				edit.Confirmed = &accounts.Choice{Account: c.Account, Model: c.Model, Reasoning: provider.Reasoning(c.Reasoning), Persistent: c.Persistent}
			}
			result, err := workflows.EditGrants(ctx, db, ac, group, engine, p, k, edit)
			out := grantView(result.ProjectAccess)
			if errors.Is(err, problem.Conflict) {
				out.Confirm = result.Confirm
				failStale(w, out)
				return
			}
			reply(w, r, out, providerProblem(err))
		},
	}
}

func grantView(a team.ProjectAccess) api.ProjectGrants {
	convert := func(g accounts.Grants) api.Grants {
		out := api.Grants{}
		for k, rules := range g {
			out[k] = map[string]api.ModelGrant{}
			for key, rule := range rules {
				r := api.ModelGrant{DisablePersistent: rule.DisablePersistent}
				for _, v := range rule.DisabledReasoning {
					r.DisabledReasoning = append(r.DisabledReasoning, string(v))
				}
				out[k][key] = r
			}
		}
		return out
	}
	c := a.Manager
	return api.ProjectGrants{Manager: api.Choice{Account: c.Account, Model: c.Model, Reasoning: string(c.Reasoning), Persistent: c.Persistent}, Grants: convert(a.Grants), Inactive: convert(a.Inactive)}
}
