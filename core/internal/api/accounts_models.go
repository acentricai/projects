package api

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func AccountModels(db *store.DB, log *events.Log, s *accounts.Service) Handlers {
	list := func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		defer cancel()
		k := id.Account(r.PathValue("account"))
		project := id.Project(r.PathValue("project"))
		var head int64
		rule := &accounts.ModelGrant{}
		// Capture the number before asking for the catalog. A change during a
		// slow read must still cause a refresh. Don't probe ungranted accounts.
		err := db.Read(ctx, func(tx *store.Tx) error {
			var err error
			head, err = log.Head(tx)
			if err != nil || project == "" {
				return err
			}
			g, err := team.Grants(tx, project)
			if err != nil {
				return err
			}
			if len(g[k]) == 0 {
				return accounts.ErrDenied
			}
			if model := r.PathValue("model"); model != "" {
				rule = g[k][model]
			}
			return nil
		})
		if err != nil {
			fail(w, r, err)
			return
		}
		if model := r.PathValue("model"); model != "" {
			m, err := s.ModelControls(ctx, k, model, rule)
			if err == nil && project != "" {
				err = db.Read(ctx, func(tx *store.Tx) error {
					g, err := team.Grants(tx, project)
					if err != nil {
						return err
					}
					if !reflect.DeepEqual(g[k][model], rule) {
						return problem.Conflict.Errorf("model access changed")
					}
					return nil
				})
			}
			reply(w, r, modelView(m), providerProblem(err))
			return
		}
		catalog, err := s.Catalog(ctx, k)
		if err != nil {
			fail(w, r, providerProblem(err))
			return
		}
		var rows []accounts.Model
		if project == "" {
			rows = catalog.All()
		} else {
			// Apply current grants after any wait, even when the catalog was cached.
			err = db.Read(ctx, func(tx *store.Tx) error {
				g, err := team.Grants(tx, project)
				if err != nil {
					return err
				}
				if len(g[k]) == 0 {
					return accounts.ErrDenied
				}
				rows = catalog.Choices(g)
				return nil
			})
			if err != nil {
				fail(w, r, err)
				return
			}
		}
		replyAt(w, r, head, modelViews(rows))
	}
	return Handlers{
		"GET /v1/accounts/{account}/models":                            list,
		"GET /v1/accounts/{account}/models/{model}":                    list,
		"GET /v1/projects/{project}/accounts/{account}/models":         list,
		"GET /v1/projects/{project}/accounts/{account}/models/{model}": list,
		"GET /v1/projects/{project}/accounts": func(w http.ResponseWriter, r *http.Request) {
			project := id.Project(r.PathValue("project"))
			var out []api.Account
			var head int64
			err := db.Read(r.Context(), func(tx *store.Tx) error {
				if _, err := team.Resolve(tx, team.Owner(project)); err != nil {
					return err
				}
				g, err := team.Grants(tx, project)
				if err != nil {
					return err
				}
				all, err := accounts.List(tx)
				if err != nil {
					return err
				}
				for _, a := range all {
					if len(g[a.ID]) > 0 {
						out = append(out, accountView(s, a))
					}
				}
				head, err = log.Head(tx)
				return err
			})
			if err != nil {
				fail(w, r, err)
				return
			}
			replyAt(w, r, head, out)
		},
		"POST /v1/accounts/{account}/models/preview": func(w http.ResponseWriter, r *http.Request) {
			var in api.PreviewModels
			if err := decode(w, r, &in); err != nil {
				fail(w, r, err)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
			defer cancel()
			rows, err := s.Choices(ctx, id.Account(r.PathValue("account")), accountGrants(in.Grants))
			reply(w, r, modelViews(rows), providerProblem(err))
		},
		"POST /v1/accounts/{account}/models/validate": func(w http.ResponseWriter, r *http.Request) {
			var in api.ValidateChoice
			if err := decode(w, r, &in); err != nil {
				fail(w, r, err)
				return
			}
			if string(in.Choice.Account) != r.PathValue("account") {
				fail(w, r, accounts.ErrInvalid)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
			defer cancel()
			c := accounts.Choice{Account: in.Choice.Account, Model: in.Choice.Model, Reasoning: provider.Reasoning(in.Choice.Reasoning), Persistent: in.Choice.Persistent}
			c, err := s.ValidateChoice(ctx, c, accountGrants(in.Grants))
			reply(w, r, api.Choice{Account: c.Account, Model: c.Model, Reasoning: string(c.Reasoning), Persistent: c.Persistent}, providerProblem(err))
		},
	}
}

func modelViews(rows []accounts.Model) []api.Model {
	out := make([]api.Model, len(rows))
	for i, m := range rows {
		out[i] = modelView(m)
	}
	return out
}

func modelView(m accounts.Model) api.Model {
	out := api.Model{ID: m.ID, Aliases: m.Aliases, Name: m.Name, Description: m.Description, IsDefault: m.IsDefault,
		DefaultReasoning: string(m.DefaultReasoning), RequiresReasoning: m.RequiresReasoning, Persistent: m.Persistent}
	if m.Reasoning != nil {
		levels := make([]string, len(m.Reasoning))
		for i, v := range m.Reasoning {
			levels[i] = string(v)
		}
		out.Reasoning = &levels
	}
	return out
}

func accountGrants(g api.Grants) accounts.Grants {
	out := accounts.Grants{}
	for k, rules := range g {
		out[k] = map[string]*accounts.ModelGrant{}
		for model, rule := range rules {
			m := &accounts.ModelGrant{DisablePersistent: rule.DisablePersistent}
			for _, v := range rule.DisabledReasoning {
				m.DisabledReasoning = append(m.DisabledReasoning, provider.Reasoning(v))
			}
			out[k][model] = m
		}
	}
	return out
}

// Native errors can contain private text. Keep them out of responses and logs.
func providerProblem(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := problem.Of(err); ok {
		return err
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case errors.Is(err, provider.ErrLogin):
		return problem.Conflict.Errorf("check the login for this account")
	case errors.Is(err, provider.ErrModel):
		return problem.Conflict.Errorf("this model is no longer available")
	case errors.Is(err, provider.ErrUnsupported):
		return problem.Invalid.Errorf("these settings are not supported")
	default:
		return problem.Unavailable.Errorf("the provider is unavailable")
	}
}
