package api

import (
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"net/http"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
)

func Projects(db *store.DB, log *events.Log, ac *accounts.Service, ms *machines.Service, group *team.Service) Handlers {
	return Handlers{
		"GET /v1/projects": func(w http.ResponseWriter, r *http.Request) {
			var list []api.Project
			var head int64
			err := db.Read(r.Context(), func(tx *store.Tx) error {
				rows, err := team.Projects(tx)
				if err != nil {
					return err
				}
				for _, p := range rows {
					list = append(list, projectView(p))
				}
				head, err = log.Head(tx)
				return err
			})
			if err != nil {
				fail(w, r, err)
				return
			}
			replyAt(w, r, head, list)
		},
		"POST /v1/projects": func(w http.ResponseWriter, r *http.Request) {
			var in api.CreateProject
			if err := decodeUpTo(w, r, &in, 1<<20); err != nil {
				fail(w, r, err)
				return
			}
			raw, err := json.Marshal(in, json.Deterministic(true))
			if err != nil {
				fail(w, r, err)
				return
			}
			req := store.Request{Actor: "owner", Operation: "projects.create", Key: r.Header.Get(api.KeyHeader), Digest: sha256.Sum256(raw)}
			var p team.Project
			var replay bool
			err = db.Read(r.Context(), func(tx *store.Tx) error {
				key, ok, err := store.Replay(tx, req)
				if err != nil || !ok {
					return err
				}
				replay = true
				p, err = workflows.Project(tx, id.Project(key))
				return err
			})
			if err != nil || replay {
				reply(w, r, projectView(p), err)
				return
			}
			if in.Size != "" || in.Machine == "" || in.Avatar != nil {
				fail(w, r, problem.Invalid.Errorf("only attached Machines and default avatars are supported so far"))
				return
			}
			n := team.NewProject{Name: in.Name, Grants: grants(in.Grants), Manager: team.NewMember{Machine: in.Machine}}
			c := in.Manager
			n.Manager.Choice, err = ac.ValidateChoice(r.Context(), accounts.Choice{Account: c.Account, Model: c.Model, Reasoning: provider.Reasoning(c.Reasoning), Persistent: c.Persistent}, n.Grants)
			if err != nil {
				if errors.Is(err, provider.ErrModel) || errors.Is(err, provider.ErrUnsupported) {
					err = accounts.ErrDenied
				}
				fail(w, r, err)
				return
			}
			err = db.Write(r.Context(), func(tx *store.Tx) (err error) { p, err = workflows.CreateProject(tx, ms, group, req, n); return err })
			reply(w, r, projectView(p), err)
		},
	}
}

func projectView(p team.Project) api.Project {
	return api.Project{ID: p.ID, Name: p.Name, Manager: p.Manager, Timezone: p.Timezone, Revision: 1, Avatar: api.Avatar{Gradient: new(0)}}
}

func grants(in api.Grants) accounts.Grants {
	out := make(accounts.Grants, len(in))
	for a, models := range in {
		out[a] = map[string]*accounts.ModelGrant{}
		for name, grant := range models {
			g := &accounts.ModelGrant{DisablePersistent: grant.DisablePersistent}
			for _, r := range grant.DisabledReasoning {
				g.DisabledReasoning = append(g.DisabledReasoning, provider.Reasoning(r))
			}
			out[a][name] = g
		}
	}
	return out
}
