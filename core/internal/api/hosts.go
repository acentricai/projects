package api

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"net"
	"net/http"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/automations"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/workflows"
)

func Hosts(s *hosts.Service) Handlers {
	return Handlers{
		"GET /v1/hosts/key": func(w http.ResponseWriter, r *http.Request) { reply(w, r, api.CoreKey{PublicKey: s.PublicKey()}, nil) },
		"POST /v1/hosts": func(w http.ResponseWriter, r *http.Request) {
			var reg api.HostRegistration
			if err := decode(w, r, &reg); err != nil {
				fail(w, r, err)
				return
			}
			if !(reg.Mode == "reverse-ws" && reg.Endpoint == "" || reg.Mode == "websocket" && reg.Endpoint != "") {
				fail(w, r, problem.Invalid.Errorf("expected reverse-ws or websocket with a dial target"))
				return
			}
			digest, err := json.Marshal(reg)
			if err != nil {
				fail(w, r, err)
				return
			}
			req := store.Request{Actor: "owner", Operation: "hosts/register", Key: r.Header.Get(api.KeyHeader), Digest: sha256.Sum256(digest)}
			err = s.Enroll(r.Context(), req, reg.ID, reg.PublicKey, reg.Endpoint)
			reply(w, r, api.HostRegistered{ID: reg.ID}, err)
		},
		"GET /v1/hosts": func(w http.ResponseWriter, r *http.Request) {
			var list []api.HostStatus
			for _, st := range s.List() {
				list = append(list, api.HostStatus(st))
			}
			reply(w, r, list, nil)
		},
		"GET /v1/hosts/{host}": func(w http.ResponseWriter, r *http.Request) {
			h, err := id.Parse[id.Host](r.PathValue("host"))
			if err != nil {
				fail(w, r, err)
				return
			}
			st, err := s.Status(h)
			reply(w, r, api.HostStatus(st), err)
		},
		"POST /v1/hosts/{host}/refresh": func(w http.ResponseWriter, r *http.Request) {
			h, err := id.Parse[id.Host](r.PathValue("host"))
			if err == nil {
				err = s.Refresh(h)
			}
			reply(w, r, nil, err)
		},
		"POST /v1/hosts/{host}/probe": func(w http.ResponseWriter, r *http.Request) {
			host, err := id.Parse[id.Host](r.PathValue("host"))
			if err == nil {
				err = s.Probe(r.Context(), host)
			}
			reply(w, r, nil, err)
		},
		"DELETE /v1/hosts/{host}": func(w http.ResponseWriter, r *http.Request) {
			host, err := id.Parse[id.Host](r.PathValue("host"))
			if err == nil {
				err = s.Revoke(r.Context(), host)
			}
			reply(w, r, nil, err)
		},
	}
}

// ServeInbound is separate from the owner sockets. Every inbound handler
// must authenticate its own caller.
func ServeInbound(ctx context.Context, ln net.Listener, p workflows.Personal, rules *automations.Service) error {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /machine/connect", p.Hosts.ReverseWebSocket)
	installerRoutes(mux, p)
	webhookRoute(mux, rules)
	return serve(ctx, ln, mux)
}
