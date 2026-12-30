package api

import (
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"unicode/utf8"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/resources"
)

func Resources(s *resources.Service) Handlers {
	const list = "/v1/projects/{project}/resources"
	const item = list + "/{resource}"
	const grants = "/v1/projects/{project}/members/{member}/resources"
	owner := func(r *http.Request) resources.Access { return s.Owner(id.Project(r.PathValue("project"))) }
	rid := func(r *http.Request) id.Resource { return id.Resource(r.PathValue("resource")) }
	show := func(w http.ResponseWriter, r *http.Request) {
		member := id.Member(r.PathValue("member"))
		page, err := owner(r).List(r.Context(), member)
		if err != nil {
			fail(w, r, err)
			return
		}
		rows := make([]api.Resource, 0, len(page.Rows))
		for _, v := range page.Rows {
			rows = append(rows, resourceSummary(v))
		}
		if member != "" {
			replyAt(w, r, page.Change, rows)
			return
		}
		replyAt(w, r, page.Change, api.ResourceSettings{Ready: page.Ready, Resources: rows})
	}
	change := func(w http.ResponseWriter, r *http.Request) {
		var edit api.EditResource
		if r.Method == http.MethodPatch {
			if err := decodeUpTo(w, r, &edit, 64<<10); err != nil {
				fail(w, r, err)
				return
			}
		} else {
			var in api.ResourceRevision
			if err := decode(w, r, &in); err != nil {
				fail(w, r, err)
				return
			}
			edit.Revision = in.Revision
		}
		if edit.Revision < 1 {
			fail(w, r, problem.Invalid.Errorf("a positive revision is required"))
			return
		}
		access := owner(r)
		ref := resources.Ref{ProjectID: id.Project(r.PathValue("project")), ID: rid(r), Revision: edit.Revision}
		var v resources.Resource
		var err error
		switch r.Method {
		case http.MethodPatch:
			v, err = access.Update(r.Context(), ref, resources.Edits{Name: edit.Name, Description: edit.Description, URL: edit.URL, BearerToken: edit.BearerToken})
		case http.MethodDelete:
			err = access.Delete(r.Context(), ref)
		case http.MethodPost:
			v, err = access.Refresh(r.Context(), ref)
		}
		if errors.Is(err, resources.ErrConflict) {
			if now, e := access.Get(r.Context(), ref.ID); e == nil && now.Revision != ref.Revision {
				failStale(w, resourceSummary(now))
				return
			}
		}
		if r.Method == http.MethodDelete {
			reply(w, r, nil, err)
			return
		}
		resourceSaved(w, r, v, err)
	}
	grant := func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength != 0 {
			fail(w, r, problem.Invalid.Errorf("unexpected request body"))
			return
		}
		reply(w, r, nil, owner(r).SetMember(r.Context(), id.Member(r.PathValue("member")), rid(r), r.Method == http.MethodPut))
	}
	return Handlers{
		"GET " + list:                      show,
		"GET " + grants:                    show,
		"PUT " + grants + "/{resource}":    grant,
		"DELETE " + grants + "/{resource}": grant,
		"PATCH " + item:                    change,
		"DELETE " + item:                   change,
		"POST " + item + "/refresh":        change,
		"POST " + list: func(w http.ResponseWriter, r *http.Request) {
			var in api.CreateResource
			if err := decodeUpTo(w, r, &in, 64<<10); err != nil {
				fail(w, r, err)
				return
			}
			spec := resources.Spec{Name: in.Name, Description: in.Description, Endpoint: resources.Endpoint{URL: in.URL}}
			var rights *resources.Rights
			if in.Manager != nil {
				rights = new(resources.Rights(*in.Manager))
			}
			v, err := owner(r).Register(r.Context(), r.Header.Get(api.KeyHeader), spec, in.BearerToken, rights)
			resourceSaved(w, r, v, err)
		},
		"GET " + item + "/tools": func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			rev, err := strconv.ParseInt(q.Get("revision"), 10, 64)
			if err != nil || len(q["revision"]) != 1 || rev < 1 {
				fail(w, r, problem.Invalid.Errorf("a positive revision is required"))
				return
			}
			v, err := owner(r).Get(r.Context(), rid(r))
			if err != nil {
				fail(w, r, err)
				return
			}
			if v.Revision != rev {
				failStale(w, resourceSummary(v))
				return
			}
			reply(w, r, resourceTools(v), nil)
		},
		"GET " + item: func(w http.ResponseWriter, r *http.Request) {
			v, err := owner(r).Get(r.Context(), rid(r))
			if err != nil {
				fail(w, r, err)
				return
			}
			p := v.Policy
			reply(w, r, api.ResourceDetail{Resource: resourceSummary(v), Tools: resourceTools(v), ManagedBy: string(p.ManagedBy), Manager: api.ResourceRights(p.Manager), Members: p.Members, PendingRevocations: p.Pending}, nil)
		},
		"PUT " + item + "/manager": func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Use      *bool `json:"use"`
				Delegate *bool `json:"delegate"`
			}
			if err := decode(w, r, &in); err != nil {
				fail(w, r, err)
				return
			}
			if in.Use == nil || in.Delegate == nil {
				fail(w, r, problem.Invalid.Errorf("both use and delegate are required"))
				return
			}
			reply(w, r, nil, owner(r).SetManager(r.Context(), rid(r), resources.Rights{Use: *in.Use, Delegate: *in.Delegate}))
		},
		"POST " + item + "/call": func(w http.ResponseWriter, r *http.Request) {
			var in api.ResourceCall
			if err := decodeUpTo(w, r, &in, resources.MaxWire); err != nil {
				fail(w, r, err)
				return
			}
			input := resources.Input{Tool: in.Tool, Args: in.Args}
			if in.Stdin != nil {
				input.Stdin = []byte(*in.Stdin)
			}
			if in.StdinBase64 != nil {
				data, err := base64.StdEncoding.DecodeString(*in.StdinBase64)
				if err != nil || in.Stdin != nil {
					fail(w, r, problem.Invalid.Errorf("invalid resource input"))
					return
				}
				input.Stdin = data
			}
			result, err := owner(r).Call(r.Context(), r.Header.Get(api.KeyHeader), rid(r), input)
			out := api.ResourceResult{ExitCode: result.ExitCode}
			out.Stdout, out.StdoutBase64 = resourceStream(result.Stdout)
			out.Stderr, out.StderrBase64 = resourceStream(result.Stderr)
			reply(w, r, out, err)
		},
	}
}

func resourceStream(b []byte) (*string, string) {
	if utf8.Valid(b) {
		return new(string(b)), ""
	}
	return nil, base64.StdEncoding.EncodeToString(b)
}

func resourceSaved(w http.ResponseWriter, r *http.Request, v resources.Resource, err error) {
	if errors.Is(err, resources.ErrAuth) || errors.Is(err, resources.ErrResponse) {
		w.Header().Set("Cache-Control", "no-store")
		write(w, http.StatusUnprocessableEntity, describe(err))
		return
	}
	reply(w, r, resourceSummary(v), err)
}
func resourceSummary(v resources.Resource) api.Resource {
	return api.Resource{ID: v.ID, Name: v.Name, Description: v.Description, Revision: v.Revision, URL: v.Endpoint.URL, HasBearerToken: v.HasBearerToken, ToolCount: v.ToolCount}
}
func resourceTools(v resources.Resource) []api.ResourceTool {
	tools := make([]api.ResourceTool, 0, len(v.Tools))
	for _, t := range v.Tools {
		tools = append(tools, api.ResourceTool(t))
	}
	return tools
}
