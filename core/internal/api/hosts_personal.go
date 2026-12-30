package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/workflows"
)

func Personal(p workflows.Personal, log *events.Log) Handlers {
	// Pin the change number and the rows to the same SQLite snapshot.
	list := func(w http.ResponseWriter, r *http.Request, read func(*store.Tx) (any, error)) {
		var number int64
		var value any
		err := p.DB.Read(r.Context(), func(tx *store.Tx) error {
			var err error
			if number, err = log.Head(tx); err != nil {
				return err
			}
			value, err = read(tx)
			return err
		})
		if err != nil {
			fail(w, r, err)
			return
		}
		replyAt(w, r, number, value)
	}

	return Handlers{
		"GET /v1/personal-machines": func(w http.ResponseWriter, r *http.Request) {
			list(w, r, func(tx *store.Tx) (any, error) {
				list, err := p.List(tx)
				var out []api.PersonalMachine
				for _, m := range list {
					out = append(out, api.PersonalMachine(m))
				}
				return out, err
			})
		},
		"DELETE /v1/personal-machines/{machine}": func(w http.ResponseWriter, r *http.Request) {
			m, err := id.Parse[id.Machine](r.PathValue("machine"))
			if err == nil {
				err = p.Disconnect(r.Context(), m)
			}
			reply(w, r, nil, err)
		},
		"GET /v1/machine-links": func(w http.ResponseWriter, r *http.Request) {
			label, err := clientLabel(r)
			if err != nil {
				fail(w, r, err)
				return
			}
			list(w, r, func(tx *store.Tx) (any, error) {
				links, err := p.Links.Current(tx, label)
				var out []api.MachineLink
				for _, link := range links {
					out = append(out, api.MachineLink(link))
				}
				return out, err
			})
		},
		"POST /v1/machine-links": func(w http.ResponseWriter, r *http.Request) {
			label, err := clientLabel(r)
			if err != nil {
				fail(w, r, err)
				return
			}
			link, err := p.Links.Issue(r.Context(), label, r.Header.Get(api.KeyHeader))
			reply(w, r, api.MachineLink(link), err)
		},
		"DELETE /v1/machine-links/{link}": func(w http.ResponseWriter, r *http.Request) {
			label, err := clientLabel(r)
			if err != nil {
				fail(w, r, err)
				return
			}
			m, err := id.Parse[id.Machine](r.PathValue("link"))
			if err == nil {
				err = p.Links.Cancel(r.Context(), label, m)
			}
			reply(w, r, nil, err)
		},
	}
}

// Only the installer uses these routes. A client label, browser cookie or
// claimed public key is never a substitute for the live invitation.
func installerRoutes(mux *http.ServeMux, p workflows.Personal) {
	handle := func(pattern string, serve func(http.ResponseWriter, *http.Request, hosts.Invitation, string)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok || len(r.Header.Values("Authorization")) != 1 {
				w.WriteHeader(401)
				return
			}
			invitation, err := p.Links.Authorize(r.Context(), token)
			if errors.Is(err, hosts.ErrInvitation) {
				w.WriteHeader(401)
				return
			}
			if err != nil {
				w.WriteHeader(503)
				return
			}
			serve(w, r, invitation, token)
		})
	}
	handle("GET /machine/install", func(w http.ResponseWriter, r *http.Request, a hosts.Invitation, token string) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(p.Links.Script(a, token)))
	})
	handle("GET /machine/package/{version}/{platform}", func(w http.ResponseWriter, r *http.Request, a hosts.Invitation, _ string) {
		data, err := p.Links.Archive(a, r.PathValue("version"), r.PathValue("platform"))
		if err != nil {
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(data)
	})
	for _, action := range []string{"register", "update"} {
		handle("POST /machine/"+action, func(w http.ResponseWriter, r *http.Request, _ hosts.Invitation, token string) {
			var reg api.HostRegistration
			if err := decodeUpTo(w, r, &reg, 16<<10); err != nil {
				fail(w, r, err)
				return
			}
			err := p.Complete(r.Context(), token, hosts.Registration(reg), action == "update")
			if errors.Is(err, hosts.ErrInvitation) {
				w.WriteHeader(401)
				return
			}
			reply(w, r, nil, err)
		})
	}
}
