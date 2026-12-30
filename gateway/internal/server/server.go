// Package server is what Gateway shows to browsers.
//
// Does: passes the browser routes of Core on, and nothing else of Core.
// Owns: nothing yet. Later paired devices, sessions and preview addresses.
// Not here: anything about projects, members or Machines.
package server

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"

	"github.com/acentricai/projects/core/api"
)

// New returns the handler. core is the path of client.sock.
func New(core string) http.Handler { return build(core, api.Routes) }

func build(core string, routes []api.Route) http.Handler {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host, r.Out.Host = "http", "core", "core"
			// Core must see only what Gateway means to say.
			for _, name := range []string{"Cookie", "Authorization", "Origin", "Referer"} {
				r.Out.Header.Del(name)
			}
		},
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", core)
		}},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() == nil {
				slog.Error("Core did not answer", "error", err)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"code":"unavailable","message":"Core is not running"}` + "\n"))
		},
	}
	// Every route is registered, also those that browsers may not call. A browser
	// route with a wildcard could otherwise carry a request to a more specific
	// route that Core knows and Gateway does not.
	mux := http.NewServeMux()
	for _, r := range routes {
		if r.For == api.Browser {
			mux.Handle(r.Pattern(), proxy)
		} else {
			mux.Handle(r.Pattern(), http.NotFoundHandler())
		}
	}
	return mux
}
