package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/problem"
)

// Handlers maps api.Route.Pattern to the code. Each module has a function here
// that returns its handlers.
type Handlers map[string]http.HandlerFunc

// Server serves the routes of core/api, separated by audience.
type Server struct{ client, operator http.Handler }

// New checks that routes and handlers match each other.
func New(groups ...Handlers) (*Server, error) {
	return build(api.Routes, append(groups, notYet(planned))...)
}

func build(routes []api.Route, groups ...Handlers) (*Server, error) {
	if err := api.Check(routes); err != nil {
		return nil, err
	}
	all := Handlers{}
	for _, g := range groups {
		for pattern, h := range g {
			if all[pattern] != nil {
				return nil, fmt.Errorf("%q has two handlers", pattern)
			}
			all[pattern] = h
		}
	}
	client, operator := http.NewServeMux(), http.NewServeMux()
	for _, r := range routes {
		h := all[r.Pattern()]
		if h == nil {
			return nil, fmt.Errorf("%q has no handler", r.Pattern())
		}
		delete(all, r.Pattern())
		if r.Key {
			h = needsKey(h)
		}
		operator.HandleFunc(r.Pattern(), h)
		// Both sockets know every route. Otherwise a request for an operator route
		// could match the wildcard of another one on client.sock.
		if r.For == api.Operator {
			h = noRoute
		}
		client.HandleFunc(r.Pattern(), h)
	}
	for pattern := range all {
		return nil, fmt.Errorf("%q is not listed in core/api", pattern)
	}
	for _, mux := range []*http.ServeMux{client, operator} {
		mux.HandleFunc("/", noRoute)
	}
	return &Server{client: client, operator: operator}, nil
}

func noRoute(w http.ResponseWriter, r *http.Request) {
	fail(w, r, problem.NotFound.Errorf("no such route"))
}

func needsKey(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(api.KeyHeader) == "" {
			fail(w, r, problem.Invalid.Errorf("the %s header is missing", api.KeyHeader))
			return
		}
		h(w, r)
	}
}

// Serve answers on both sockets until ctx ends or one of them fails. Requests
// that are still running then get five seconds. Everyone who can connect to a
// socket acts as the owner, so the files must be private.
func (s *Server) Serve(ctx context.Context, client, operator net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 2)
	go func() { defer cancel(); done <- serve(ctx, client, s.client) }()
	go func() { defer cancel(); done <- serve(ctx, operator, s.operator) }()
	return errors.Join(<-done, <-done)
}

func serve(ctx context.Context, ln net.Listener, h http.Handler) error {
	srv := &http.Server{
		Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second,
		// Ends streams, which would otherwise keep Shutdown waiting.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	stopped := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(stopped)
		grace, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if srv.Shutdown(grace) != nil {
			srv.Close()
		}
	})
	err := srv.Serve(ln)
	if stop() { // Serve failed by itself.
		srv.Close()
		return err
	}
	<-stopped
	return nil
}
