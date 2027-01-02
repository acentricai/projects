// Package server is what Gateway shows to browsers.
//
// Does: checks where a request comes from and who sends it, serves the web
// client, pairs browsers, and passes Core's browser routes on.
// Owns: the session cookie and the limit on pairing attempts.
// Not here: anything about projects, members or Machines, and any Core route by
// name, except for previews and for dropping what was pending for a removed device.
package server

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/gateway/internal/devices"
	"github.com/acentricai/projects/gateway/internal/previews"
)

type Config struct {
	CaddyPort uint16 // Local listener. Zero with no TLS or an external proxy.
	Origin    string // Where browsers find Gateway, such as https://projects.example.com.
	Core      string // Path of client.sock.
	Web       fs.FS  // The built web client. Nil serves none, for development with Vite.
	Releases  fs.FS  // All installed releases, each with its web client in web/. May be nil.
	DB        *sql.DB
}

type Server struct {
	origin   *url.URL
	devices  *devices.Devices
	previews *previews.Previews
	core     *core
	limits   limiter
	mux      *http.ServeMux
	handler  http.Handler
	policy   string // Of the web client's page.
}

func New(c Config) (*Server, error) { return build(c, api.Routes) }

func build(c Config, routes []api.Route) (*Server, error) {
	origin, err := parseOrigin(c.Origin)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	s := &Server{origin: origin, devices: devices.New(c.DB), core: newCore(c.Core), mux: mux, handler: compress(mux), policy: pagePolicy(origin)}
	s.previews = previews.New(c.DB, s.devices, s.core, origin, c.CaddyPort)
	s.mux.HandleFunc("POST /api/pair", s.pair)
	s.mux.HandleFunc("GET /api/session", s.paired(s.session))
	s.mux.HandleFunc("DELETE /api/session", s.paired(s.signOut))
	s.mux.HandleFunc("GET /api/devices", s.paired(s.list))
	s.mux.HandleFunc("GET /api/devices/events", s.paired(s.events))
	s.mux.HandleFunc("DELETE /api/devices/{id}", s.paired(s.remove))
	s.mux.HandleFunc("POST /api/pairing-keys", s.paired(s.newKey))
	s.mux.HandleFunc("DELETE /api/pairing-keys/{id}", s.paired(s.cancelKey))
	s.mux.HandleFunc(openPreview, s.paired(s.openPreview))
	// Every route of Core is registered, also those that browsers may not call. A
	// browser route with a wildcard could otherwise carry a request to a more
	// specific route that Core knows and Gateway does not.
	for _, r := range routes {
		switch {
		case r.Pattern() == openPreview: // Answered above.
		case r.For == api.Browser:
			s.mux.HandleFunc(r.Pattern(), s.paired(s.core.pass))
		default:
			s.mux.HandleFunc(r.Pattern(), notFound)
		}
	}
	s.mux.HandleFunc("/api/", notFound)
	s.mux.HandleFunc("/v1/", notFound)
	if c.Web != nil {
		if err := s.web(c.Web, c.Releases); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// parseOrigin accepts only what a browser would send as Origin, so that both can
// be compared as text.
func parseOrigin(text string) (*url.URL, error) {
	u, err := url.Parse(text)
	if err == nil && u.Hostname() != "" && text == strings.ToLower(u.Scheme+"://"+u.Host) {
		local := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"
		if u.Scheme == "https" && u.Port() != "443" || u.Scheme == "http" && local && u.Port() != "80" {
			return u, nil
		}
	}
	return nil, errors.New("the origin must look like https://projects.example.com, or be an http address on localhost")
}

// web serves the page at the addresses that the client knows. See route.ts there.
func (s *Server) web(files, releases fs.FS) error {
	if _, err := fs.Stat(files, "index.html"); err != nil {
		return fmt.Errorf("the web client is missing: %w", err)
	}
	page := func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, files, "index.html") }
	for _, path := range []string{"/{$}", "/pair", "/new", "/projects/{project}/members/{member}", "/projects/{project}/crew",
		"/settings", "/settings/accounts", "/settings/machines", "/settings/resources"} {
		s.mux.HandleFunc("GET "+path, page)
	}
	static := http.FileServerFS(files)
	s.mux.Handle("GET /favicon.svg", static)
	s.mux.HandleFunc("GET /assets/{file}", func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.PathValue("file"), "/") { // It was encoded.
			notFound(w, r)
			return
		}
		// The names contain a digest. The file server takes this back for an error.
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		if _, err := fs.Stat(files, "assets/"+r.PathValue("file")); err != nil && releases != nil {
			if name := released(releases, r.PathValue("file")); name != "" {
				http.ServeFileFS(w, r, releases, name)
				return
			}
		}
		static.ServeHTTP(w, r)
	})
	return nil
}

// released finds a file of the web client in any installed release. A tab that was
// open during an update still asks for those of the release it came from.
func released(releases fs.FS, file string) string {
	entries, _ := fs.ReadDir(releases, ".")
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") { // Not installed yet.
			continue
		}
		name := e.Name() + "/web/assets/" + file
		if info, err := fs.Stat(releases, name); err == nil && info.Mode().IsRegular() {
			return name
		}
	}
	return ""
}

// Whatever Core returns, such as a file from a member, never runs as a page.
const dataPolicy = "default-src 'none'; frame-ancestors 'none'"

// pagePolicy is for the web client. xterm makes style rules for the size and colors
// of its characters. The pane shows previews and other sites in a frame, and sends
// tickets to previews. web/journeys/fake.ts has the same policy.
func pagePolicy(origin *url.URL) string {
	connect := strings.TrimSpace("'self' " + previews.Origins(origin))
	return "default-src 'self'; style-src 'self' 'unsafe-inline'; connect-src " + connect + "; frame-src https:; img-src 'self' data:; " +
		"frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'"
}

// ServeHTTP checks what holds for every request, whoever sends it.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if label, ok := s.previews.Label(r.Host); ok {
		s.previews.Serve(w, r, label)
		return
	}
	data := strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/v1/")
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", s.policy)
	if data {
		h.Set("Content-Security-Policy", dataPolicy)
	}
	if !strings.EqualFold(r.Host, s.origin.Host) {
		// Caddy asks this on the loopback address before it gets a certificate.
		if at, err := netip.ParseAddrPort(r.Host); err == nil && at.Addr().IsLoopback() && r.Method == http.MethodGet && r.URL.Path == "/preview-allowed" {
			s.previewAllowed(w, r)
			return
		}
		fail(w, http.StatusMisdirectedRequest, api.CodeNotFound, "Gateway has another address")
		return
	}
	// The cookie also comes along from other subdomains, such as previews. So the
	// origin must be exactly ours wherever something can change, also for pairing,
	// and for WebSockets, which other sites may open and read.
	if r.Method != http.MethodGet && r.Method != http.MethodHead || r.Header.Get("Upgrade") != "" {
		if o := r.Header.Values("Origin"); len(o) != 1 || o[0] != s.origin.String() {
			fail(w, http.StatusForbidden, api.CodeDenied, "this request comes from another site")
			return
		}
	}
	if site := r.Header.Get("Sec-Fetch-Site"); data && site != "" && site != "same-origin" {
		fail(w, http.StatusForbidden, api.CodeDenied, "this request comes from another site")
		return
	}
	s.handler.ServeHTTP(w, r)
}

// bodyLimit is how long a paired browser may take to send a request, such as a
// large file. The web client gives up after three minutes.
const bodyLimit = 200 * time.Second

// paired lets only paired browsers in. The request ends when the device is removed.
func (s *Server) paired(next func(http.ResponseWriter, *http.Request, devices.Device)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, err := s.devices.Enter(r.Context(), s.token(r))
		if err != nil {
			failed(w, err)
			return
		}
		defer session.Leave()
		// Until here the short limit of the HTTP server holds. It would end a stream.
		var limit time.Time
		if r.Method != http.MethodGet {
			limit = time.Now().Add(bodyLimit)
		}
		_ = http.NewResponseController(w).SetReadDeadline(limit)
		next(w, r.WithContext(session.Context), session.Device)
	}
}

// Run cleans up after removed devices until ctx ends.
func (s *Server) Run(ctx context.Context) { s.devices.Run(ctx, s.core.drop) }

// Close releases idle connections to Core and the prepared session statements.
func (s *Server) Close() error {
	s.core.transport.CloseIdleConnections()
	return s.devices.Close()
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.MarshalWrite(w, v)
}

func fail(w http.ResponseWriter, status int, code api.ErrorCode, message string) {
	reply(w, status, api.Error{Code: code, Message: message})
}

func notFound(w http.ResponseWriter, _ *http.Request) {
	fail(w, http.StatusNotFound, api.CodeNotFound, "there is no such address")
}

// Codes that only Gateway uses.
const (
	codeSignedOut     api.ErrorCode = "signed_out"
	codeAlreadyPaired api.ErrorCode = "already_paired"
	codeInvalidKey    api.ErrorCode = "invalid_key"
	codeInvalidName   api.ErrorCode = "invalid_name"
	codeTooManyTries  api.ErrorCode = "too_many_tries"
)

func failed(w http.ResponseWriter, err error) {
	var refusal *previews.Refusal
	switch {
	case errors.As(err, &refusal):
		fail(w, refusal.Status, refusal.Code, refusal.Message)
	case errors.Is(err, devices.ErrSignedOut):
		fail(w, http.StatusUnauthorized, codeSignedOut, err.Error())
	case errors.Is(err, devices.ErrInvalidKey):
		fail(w, http.StatusBadRequest, codeInvalidKey, err.Error())
	case errors.Is(err, devices.ErrName):
		fail(w, http.StatusBadRequest, codeInvalidName, err.Error())
	default:
		slog.Error("a request failed", "error", err)
		fail(w, http.StatusInternalServerError, api.CodeInternal, "internal error")
	}
}
