package api

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"net/http"
	"time"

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
		"PATCH /v1/projects/{project}":          editProject(db, group, ms),
		"GET /v1/projects/{project}/machines":   machineDefaults(db, ms),
		"PATCH /v1/projects/{project}/machines": editMachineDefaults(db, group, ms),
		"GET /v1/projects": func(w http.ResponseWriter, r *http.Request) {
			var list []api.Project
			var head int64
			err := db.Read(r.Context(), func(tx *store.Tx) error {
				rows, err := team.Projects(tx)
				if err != nil {
					return err
				}
				for _, p := range rows {
					out, err := projectView(tx, p)
					if err != nil {
						return err
					}
					list = append(list, out)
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
		"GET /v1/projects/{project}": func(w http.ResponseWriter, r *http.Request) {
			var out api.Project
			p := id.Project(r.PathValue("project"))
			err := db.Read(r.Context(), func(tx *store.Tx) (err error) {
				out, err = readProject(tx, p)
				if err != nil {
					return err
				}
				out.Description, err = team.Description(tx, p)
				return err
			})
			reply(w, r, out, err)
		},
		"GET /v1/projects/{project}/avatar/{version}": func(w http.ResponseWriter, r *http.Request) {
			var data []byte
			err := db.Read(r.Context(), func(tx *store.Tx) (err error) {
				data, err = team.ProjectPicture(tx, id.Project(r.PathValue("project")), r.PathValue("version"))
				return err
			})
			picture(w, r, data, err)
		},
		"POST /v1/projects": createProject(db, ac, ms, group),
		"POST /v1/projects/{project}/provision": func(w http.ResponseWriter, r *http.Request) {
			var in api.RetryMachineSetup
			if err := decode(w, r, &in); err != nil {
				fail(w, r, err)
				return
			}
			raw, err := json.Marshal(in)
			if err != nil {
				fail(w, r, err)
				return
			}
			p := id.Project(r.PathValue("project"))
			req := store.Request{Scope: string(p), Actor: "owner", Operation: "projects.provision", Key: r.Header.Get(api.KeyHeader), Digest: sha256.Sum256(raw)}
			var out api.Project
			service := workflows.Provisioning{Log: log, Machines: ms}
			err = db.Write(r.Context(), func(tx *store.Tx) (err error) {
				if err := service.RetryProject(tx, p, req, in.Attempt, in.UseProjectSetup); err != nil {
					return err
				}
				out, err = readProject(tx, p)
				return err
			})
			reply(w, r, out, err)
		},
	}
}

func picture(w http.ResponseWriter, r *http.Request, data []byte, err error) {
	if err != nil {
		fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(data)
}

func readProject(tx *store.Tx, key id.Project) (api.Project, error) {
	p, err := team.ProjectByID(tx, key)
	if err != nil {
		return api.Project{}, err
	}
	return projectView(tx, p)
}

func projectView(tx *store.Tx, p team.Project) (api.Project, error) {
	out := api.Project{ID: p.ID, Name: p.Name, Manager: p.Manager, MemberCount: p.MemberCount, Timezone: p.Timezone, Revision: p.Revision}
	if p.Avatar == "" {
		out.Avatar.Gradient = &p.Gradient
	} else {
		out.Avatar.Picture = "/v1/projects/" + string(p.ID) + "/avatar/" + p.Avatar
	}
	st, err := machines.ProvisionStatus(tx, p.Machine)
	if err != nil {
		return api.Project{}, err
	}
	out.ManagerPlace, out.Folder = st.Place, st.Folder
	out.Places, _, err = team.MemberPlaces(tx, p.ID)
	if err != nil {
		return api.Project{}, err
	}
	if st.State != machines.Attached || st.Problem != "" {
		out.Setup = &api.ProjectSetup{Problem: st.Problem, Attempt: st.Setup.Attempt, Reason: st.Setup.Reason}
	}
	return out, nil
}

func createProject(db *store.DB, ac *accounts.Service, ms *machines.Service, group *team.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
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
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		req := store.Request{Actor: "owner", Operation: "projects.create", Key: r.Header.Get(api.KeyHeader), Digest: sha256.Sum256(raw)}
		// Check before looking up the current model or the Machine. A concurrent
		// winner can also make a previously valid request fail validation.
		var out api.Project
		replay := func() bool {
			var found bool
			err := db.Read(ctx, func(tx *store.Tx) error {
				result, ok, err := store.Replay(tx, req)
				if errors.Is(err, store.ErrConflict) && req.Key == "first-project" {
					key, _, e := store.Result(tx, req.Scope, req.Actor, req.Operation, req.Key)
					if e != nil {
						return e
					}
					out, e = readProject(tx, id.Project(key))
					if e != nil && !errors.Is(e, problem.NotFound) {
						return e
					}
				}
				if err != nil || !ok {
					return err
				}
				found = true
				out, err = readProject(tx, id.Project(result))
				return err
			})
			if errors.Is(err, store.ErrConflict) && out.ID != "" {
				failStale(w, out)
				return true
			}
			if found || err != nil {
				reply(w, r, out, err)
				return true
			}
			return false
		}
		if replay() {
			return
		}
		n, err := projectDraft(ctx, ac, in)
		if err == nil {
			err = db.Write(ctx, func(tx *store.Tx) error {
				p, err := workflows.CreateProject(tx, ms, group, req, n)
				if err != nil {
					return err
				}
				out, err = readProject(tx, p)
				return err
			})
		}
		if err != nil && replay() {
			return
		}
		reply(w, r, out, err)
	}
}

func projectDraft(ctx context.Context, ac *accounts.Service, in api.CreateProject) (team.NewProject, error) {
	n := team.NewProject{
		Name: in.Name, Size: in.Size, Grants: accountGrants(in.Grants), Manager: team.NewMember{Machine: in.Machine},
		ManagerPlace: in.ManagerPlace, Places: in.Places, Folder: in.Folder,
	}
	if in.ManagerPlace != "" && in.Machine != "" {
		return n, problem.Invalid.Errorf("choose a place or a Machine, not both")
	}
	if in.ManagerPlace == "" && (in.Size == "") == (in.Machine == "") {
		return n, problem.Invalid.Errorf("choose a Machine or a sandbox size")
	}
	if in.Avatar != nil {
		avatar, err := team.NewAvatar(in.Avatar.Gradient, in.Avatar.Picture)
		if err != nil {
			return n, err
		}
		n.Avatar = avatar
	}
	c := in.Manager
	if n.Grants[c.Account][c.Model] == nil {
		return n, accounts.ErrDenied
	}
	for k, rules := range n.Grants {
		if len(rules) == 0 {
			return n, accounts.ErrDenied
		}
		if err := workflows.CheckGrantChanges(ctx, ac, k, nil, nil, rules); err != nil {
			return n, providerProblem(err)
		}
	}
	var err error
	if c.Reasoning == "" && !c.Persistent {
		n.Manager.Choice, err = ac.InitialChoice(ctx, c.Account, c.Model, n.Grants)
	} else {
		n.Manager.Choice, err = ac.ValidateChoice(ctx, choiceOf(c), n.Grants)
	}
	if errors.Is(err, provider.ErrModel) || errors.Is(err, provider.ErrUnsupported) {
		err = accounts.ErrDenied
	}
	return n, providerProblem(err)
}
