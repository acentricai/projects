package server

import (
	"bufio"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/gateway/internal/devices"
	"github.com/acentricai/projects/gateway/internal/previews"
	"github.com/acentricai/projects/gateway/internal/state"
)

const origin = "https://projects.example.test"

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

var testRoutes = []api.Route{
	{Method: "GET", Path: "/v1/open/{id}", For: api.Browser},
	{Method: "POST", Path: "/v1/open", For: api.Browser},
	{Method: "GET", Path: "/v1/terminal", For: api.Browser},
	{Method: "GET", Path: "/v1/front", For: api.Front},
	{Method: "GET", Path: "/v1/operator", For: api.Operator},
	{Method: "GET", Path: "/v1/open/front", For: api.Front},
	{Method: "GET", Path: "/v1/open/operator", For: api.Operator},
}

// testServer returns a Gateway in front of the given Core.
func testServer(t *testing.T, address string, core http.HandlerFunc) *Server {
	t.Helper()
	dir, err := os.MkdirTemp("", "gateway") // Short enough for a socket.
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	st, err := state.Open(dir)
	check(t, err)
	t.Cleanup(func() { st.Close() })
	path := filepath.Join(dir, "client.sock")
	ln, err := net.Listen("unix", path)
	check(t, err)
	srv := httptest.NewUnstartedServer(core)
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	s, err := build(Config{Origin: address, Core: path, DB: st.DB, Web: fstest.MapFS{
		"index.html":       {Data: []byte("<title>Projects</title>")},
		"favicon.svg":      {Data: []byte("<svg/>")},
		"secret.txt":       {Data: []byte("not public")},
		"assets/app-1a.js": {Data: []byte("run()")},
	}, Releases: fstest.MapFS{
		"one/web/assets/app-0a.js":       {Data: []byte("old()")},
		"one/web/assets/dir/app.js":      {Data: []byte("not public")},
		"one/web/index.html":             {Data: []byte("not public")},
		"one/commit":                     {Data: []byte("not public")},
		"two/web/assets/app-1a.js":       {Data: []byte("run()")},
		".stage.three/web/assets/new.js": {Data: []byte("not installed")},
	}}, testRoutes)
	check(t, err)
	return s
}

func noCore(w http.ResponseWriter, _ *http.Request) { http.Error(w, "unexpected", 500) }

func request(s *Server, cookie *http.Cookie, method, target, body string) *http.Request {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.Host = s.origin.Host
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", s.origin.String())
	if cookie != nil {
		r.AddCookie(cookie)
	}
	return r
}

func call(t *testing.T, s *Server, cookie *http.Cookie, method, target, body string, want string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, request(s, cookie, method, target, body))
	expect(t, method+" "+target, w, want)
	return w
}

// expect compares the status and, if there is one, the error code.
func expect(t *testing.T, what string, w *httptest.ResponseRecorder, want string) {
	t.Helper()
	got := fmt.Sprint(w.Code)
	var e api.Error
	if w.Code >= 400 && json.Unmarshal(w.Body.Bytes(), &e) == nil {
		got += " " + string(e.Code)
	}
	if got != want {
		t.Fatalf("%s: got %s, want %s", what, got, want)
	}
}

func decode[T any](t *testing.T, w *httptest.ResponseRecorder) (v T) {
	t.Helper()
	check(t, json.Unmarshal(w.Body.Bytes(), &v))
	return v
}

func invite(t *testing.T, s *Server) Invitation {
	t.Helper()
	in, err := s.Invite("")
	check(t, err)
	return in
}

func pairBody(key, name string) string { return `{"key":"` + key + `","name":"` + name + `"}` }

func pairBrowser(t *testing.T, s *Server) (devices.Device, *http.Cookie) {
	t.Helper()
	w := call(t, s, nil, "POST", "/api/pair", pairBody(invite(t, s).Key.Key, "Laptop"), "201")
	return decode[devices.Device](t, w), w.Result().Cookies()[0]
}

func TestBrowserSessions(t *testing.T) {
	s := testServer(t, origin, noCore)
	in := invite(t, s)
	if in.Link != origin+"/pair#"+in.Key.Key || len(in.Key.Key) != 35 {
		t.Fatal("wrong link")
	}
	body := pairBody(in.Key.Key, "Laptop")
	call(t, s, nil, "POST", "/api/pair", pairBody(in.Key.Key, "  "), "400 invalid_name")
	call(t, s, nil, "POST", "/api/pair", body+" {}", "400 invalid_key")
	call(t, s, nil, "POST", "/api/pair", strings.Replace(body, "pk_", "no_", 1), "400 invalid_key")
	call(t, s, nil, "POST", "/api/pair", strings.Replace(body, "{", `{"more":1,`, 1), "400 invalid_key")
	call(t, s, nil, "POST", "/api/pair", strings.Repeat(" ", 2048)+body, "400 invalid_key")
	w := call(t, s, nil, "POST", "/api/pair", body, "201")
	c := w.Result().Cookies()[0]
	if c.Name != "__Host-projects" || c.Domain != "" || c.Path != "/" || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.MaxAge != 90*24*3600 {
		t.Fatal("wrong cookie", c)
	}
	if strings.Contains(w.Body.String(), c.Value) || strings.Contains(w.Body.String(), in.Key.Key) {
		t.Fatal("a secret is in the answer")
	}
	call(t, s, nil, "POST", "/api/pair", body, "400 invalid_key")
	if got := call(t, s, c, "GET", "/api/session", "", "200").Result().Cookies(); len(got) != 1 || got[0].Value != c.Value {
		t.Fatal("the cookie was not renewed")
	}
	unused := invite(t, s)
	call(t, s, c, "POST", "/api/pair", pairBody(unused.Key.Key, "Again"), "409 already_paired")
	call(t, s, nil, "POST", "/api/pair", pairBody(unused.Key.Key, "Tablet"), "201")

	next := decode[Invitation](t, call(t, s, c, "POST", "/api/pairing-keys", "", "201"))
	w = call(t, s, nil, "POST", "/api/pair", pairBody(next.Key.Key, "Phone"), "201")
	phone, second := decode[devices.Device](t, w), w.Result().Cookies()[0]
	next = decode[Invitation](t, call(t, s, second, "POST", "/api/pairing-keys", "", "201"))
	w = call(t, s, c, "GET", "/api/devices", "", "200")
	if list := decode[devices.List](t, w); len(list.Devices) != 3 || list.Current != list.Devices[0].ID || list.Pending != "" || strings.Contains(w.Body.String(), next.ID) {
		t.Fatal("wrong list", w.Body)
	}
	w = call(t, s, second, "GET", "/api/devices", "", "200")
	if list := decode[devices.List](t, w); list.Current != phone.ID || list.Pending != next.ID || list.PendingExpires != next.Expires || strings.Contains(w.Body.String(), next.Key.Key) {
		t.Fatal("wrong list", w.Body)
	}
	call(t, s, c, "DELETE", "/api/pairing-keys/"+next.ID, "", "204") // Not its own.
	// With the device goes the key that it made.
	call(t, s, c, "DELETE", "/api/devices/"+phone.ID, "", "204")
	call(t, s, second, "GET", "/api/session", "", "401 signed_out")
	call(t, s, nil, "POST", "/api/pair", pairBody(next.Key.Key, "Phone"), "400 invalid_key")
	if out := call(t, s, c, "DELETE", "/api/session", "", "204").Result().Cookies(); len(out) != 1 || out[0].MaxAge >= 0 {
		t.Fatal("the cookie is still there")
	}
	call(t, s, c, "GET", "/api/devices", "", "401 signed_out")
}

func TestBrowserBoundary(t *testing.T) {
	for _, bad := range []string{"http://projects.example.test", "https://foo.example/path", "https://bad@example.test", "https://example.test/", "https://Example.test", "https://example.test:443", "//example.test", ""} {
		if _, err := parseOrigin(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, good := range []string{origin, "http://127.0.0.1:5191", "http://localhost:5191", "http://[::1]:5191"} {
		if _, err := parseOrigin(good); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}
	s := testServer(t, origin, noCore)
	_, cookie := pairBrowser(t, s)
	for _, target := range []string{"GET /devices", "GET /control", "GET /webhooks/probe", "GET /secret.txt", "GET /index.html", "GET /assets/", "GET /assets/..%2fsecret.txt", "POST /pair"} {
		method, path, _ := strings.Cut(target, " ")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, request(s, cookie, method, path, ""))
		if w.Code != 404 && w.Code != 405 {
			t.Errorf("%s: %d", target, w.Code)
		}
	}
	for _, target := range []string{"POST /api/pairing-keys", "DELETE /api/pairing-keys/x", "GET /api/devices", "DELETE /api/devices/x", "GET /api/devices/events", "GET /api/session", "DELETE /api/session", "GET /v1/open/a", "POST /v1/open", "GET /v1/terminal"} {
		method, path, _ := strings.Cut(target, " ")
		call(t, s, nil, method, path, "", "401 signed_out")
		call(t, s, &http.Cookie{Name: "projects-dev", Value: cookie.Value}, method, path, "", "401 signed_out")
	}

	// A valid cookie does not help a request from elsewhere.
	send := func(want, method, path string, change func(*http.Request)) {
		t.Helper()
		r := request(s, cookie, method, path, "")
		change(r)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		expect(t, method+" "+path, w, want)
	}
	for _, bad := range []string{"", "null", "https://sibling.example.test", origin + ".invalid", "http://projects.example.test"} {
		foreign := func(r *http.Request) {
			r.Header.Del("Origin")
			if bad != "" {
				r.Header.Set("Origin", bad)
			}
		}
		send("403 denied", "POST", "/api/pair", foreign)
		send("403 denied", "DELETE", "/api/session", foreign)
		send("403 denied", "POST", "/v1/open", foreign)
		send("403 denied", "GET", "/v1/terminal", func(r *http.Request) { foreign(r); r.Header.Set("Upgrade", "websocket") })
	}
	send("403 denied", "POST", "/v1/open", func(r *http.Request) { r.Header.Add("Origin", origin) })
	for _, site := range []string{"same-site", "cross-site", "none"} {
		from := func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", site) }
		send("403 denied", "GET", "/v1/open/a", from)
		send("403 denied", "GET", "/api/session", from)
		send("200", "GET", "/", from)
	}
	send("421 not_found", "GET", "/api/session", func(r *http.Request) { r.Host = "other.test" })
	send("403 denied", "GET", "/preview-allowed?domain=x", func(r *http.Request) { r.Host = "127.0.0.1:8788" })
	send("200", "GET", "/api/session", func(r *http.Request) { r.Host = "PROJECTS.example.test" })
	send("415 invalid", "POST", "/api/pair", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") })
}

func TestWebClient(t *testing.T) {
	const policy = "default-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self'%s; frame-src https:; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'"
	for at, previews := range map[string]string{
		origin:                      " https://*.preview.projects.example.test",
		"https://example.test:8443": " https://*.preview.example.test:8443",
		"https://192.0.2.1":         "", // An address has no subdomains.
		"http://localhost:5191":     "",
		"http://127.0.0.1:5191":     "",
	} {
		got := call(t, testServer(t, at, noCore), nil, "GET", "/", "", "200").Header().Get("Content-Security-Policy")
		if got != fmt.Sprintf(policy, previews) {
			t.Error(at, got)
		}
	}
	s := testServer(t, origin, noCore)
	for _, path := range []string{"/", "/pair", "/new", "/projects/pr-1/members/mb-2", "/projects/pr-1/members/new", "/projects/pr-1/crew", "/settings", "/settings/accounts", "/settings/machines", "/settings/resources"} {
		w := call(t, s, nil, "GET", path, "", "200")
		if h := w.Header(); !strings.Contains(w.Body.String(), "Projects") || h.Get("Cache-Control") != "no-store" ||
			h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "no-referrer" {
			t.Fatal(path, w.Header(), w.Body)
		}
	}
	call(t, s, nil, "GET", "/favicon.svg", "", "200")
	if w := call(t, s, nil, "GET", "/assets/app-1a.js", "", "200"); !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Fatal(w.Header())
	}
	// A tab from before the update asks for a file of its own release.
	if w := call(t, s, nil, "GET", "/assets/app-0a.js", "", "200"); w.Body.String() != "old()" || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") ||
		!strings.Contains(w.Header().Get("Content-Type"), "javascript") {
		t.Fatal(w.Header(), w.Body)
	}
	for _, file := range []string{"new.js", "dir", "dir/app.js", "dir%2fapp.js", "..%2findex.html", "..%2f..%2fcommit", "%2e%2e", "%2e", "*"} {
		w := httptest.NewRecorder()
		if s.ServeHTTP(w, request(s, nil, "GET", "/assets/"+file, "")); w.Code == 200 {
			t.Fatal(file, w.Body)
		}
	}
	// During an update a page may ask for a file that is not there yet.
	if w := call(t, s, nil, "GET", "/assets/app-2b.js", "", "404"); strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Fatal("browsers would remember that the file is missing")
	}
}

func TestPairingLimit(t *testing.T) {
	var l limiter
	now := time.Now()
	from := func(peer string, forwarded ...string) bool {
		r := httptest.NewRequest("POST", "/api/pair", nil)
		r.RemoteAddr = peer
		r.Header["X-Forwarded-For"] = forwarded
		return l.allow(r, now)
	}
	fill := func(peer string, forwarded ...string) {
		t.Helper()
		for range maxTries {
			if !from(peer, forwarded...) {
				t.Fatal("refused too early")
			}
		}
		if from(peer, forwarded...) {
			t.Fatal("not limited")
		}
	}
	fill("127.0.0.1:1", "9.9.9.9, 1.2.3.4")
	if from("127.0.0.1:1", "8.8.8.8", "7.7.7.7, 1.2.3.4") || !from("127.0.0.1:1", "1.2.3.4, 1.2.3.5") {
		t.Fatal("only the last address counts")
	}
	fill("5.5.5.5:1", "1.1.1.1") // Not from the proxy.
	if from("5.5.5.5:1", "2.2.2.2") {
		t.Fatal("believed a header of a browser")
	}
	fill("127.0.0.1:1", "2001:db8:0:1::1")
	if from("127.0.0.1:1", "2001:db8:0:1:ffff::2") || !from("127.0.0.1:1", "2001:db8:0:2::1") {
		t.Fatal("one /64 counts as one")
	}
	for i := 0; len(l.tries) < maxAddresses; i++ {
		from(fmt.Sprintf("10.0.%d.%d:1", i/256, i%256))
	}
	if from("11.0.0.1:1") || !from("10.0.0.1:1") {
		t.Fatal("memory is not limited")
	}
	now = now.Add(time.Minute)
	if !from("11.0.0.1:1") || !from("5.5.5.5:1") {
		t.Fatal("still limited a minute later")
	}

	s := testServer(t, origin, noCore)
	for i := 0; ; i++ {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, request(s, nil, "POST", "/api/pair", "{}"))
		if w.Code == 429 && i >= maxTries { // The minute may have changed in between.
			expect(t, "pair", w, "429 too_many_tries")
			break
		}
		if w.Code != 400 || i > 2*maxTries {
			t.Fatal(i, w.Code)
		}
	}
}

// Core sees a clean request that names the device, and only on browser routes.
func TestOnlyBrowserRoutes(t *testing.T) {
	seen := make(chan *http.Request, 1)
	s := testServer(t, origin, func(w http.ResponseWriter, r *http.Request) {
		seen <- r
		w.Header().Set("Set-Cookie", "core=1")
		if r.URL.RawQuery != "" {
			w.Header().Set("Cache-Control", "immutable")
		}
		w.Header().Set("Content-Disposition", "attachment")
		fmt.Fprint(w, r.URL)
	})
	device, cookie := pairBrowser(t, s)
	for target, want := range map[string]int{
		"GET /v1/open/a?x=1": 200, "POST /v1/open/a": 404, "GET /v1/front": 404, "GET /v1/operator": 404,
		"GET /v1/open/front": 404, "GET /v1/open/operator": 404, "GET /v1/open/%66ront": 404, "HEAD /v1/open/front": 404,
		"GET /v1/other": 404, "GET /v1/open/../operator": 307, "GET /v1/open/..%2foperator": 200, "GET //v1/operator": 307,
		"DELETE /v1/clients/x": 404, "CONNECT /v1/operator": 404,
	} {
		method, path, _ := strings.Cut(target, " ")
		r := request(s, cookie, method, path, "")
		for name, value := range map[string]string{
			"X-Forwarded-For": "1.2.3.4", "Forwarded": "for=1.2.3.4", "Authorization": "secret", "Referer": origin,
			api.ClientHeader: "someone", "X-Anything": "x", api.KeyHeader: "key", "Connection": api.ClientHeader,
		} {
			r.Header.Set(name, value)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s: %d", target, w.Code)
		}
		if want != 200 {
			if len(seen) > 0 {
				t.Fatalf("%s reached Core", target)
			}
			continue
		}
		got := <-seen
		if len(got.Header) != 3 || got.Header.Get(api.ClientHeader) != device.ID || got.Header.Get(api.KeyHeader) != "key" || got.Header.Get("Content-Type") == "" || got.Host != "core" {
			t.Errorf("Core received %v for %s", got.Header, got.Host)
		}
		// An encoded slash stays part of the parameter.
		if w.Body.String() != path {
			t.Errorf("Core received %q", w.Body)
		}
		cache := "no-store"
		if strings.Contains(path, "?") {
			cache = "immutable"
		}
		if h := w.Header(); h.Get("Set-Cookie") != "" || len(h.Values("Cache-Control")) != 1 || h.Get("Cache-Control") != cache ||
			h.Get("Content-Security-Policy") != dataPolicy || h.Get("Content-Disposition") != "attachment" {
			t.Errorf("the browser received %v", h)
		}
	}
}

func TestCoreIsDown(t *testing.T) {
	s := testServer(t, origin, noCore)
	_, cookie := pairBrowser(t, s)
	s.core = newCore(filepath.Join(t.TempDir(), "none"))
	w := httptest.NewRecorder()
	s.paired(s.core.pass)(w, request(s, cookie, "GET", "/v1/open/a", ""))
	expect(t, "open", w, "502 unavailable")
	call(t, s, cookie, "GET", "/api/session", "", "200")
}

// The routes of Gateway around a preview. The package previews tests the rest.
func TestPreviewRoutes(t *testing.T) {
	const machine = "m-aaaaaaaaaaaaaaaaaaaaaaaaaa"
	var device atomic.Value
	s := testServer(t, origin, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(api.ClientHeader) != device.Load() {
			http.Error(w, "wrong label", 500)
			return
		}
		switch r.Method + " " + r.URL.String() {
		case "POST /v1/projects/pr-1/members/mb-1/previews":
			fmt.Fprint(w, `{"machine":"`+machine+`","left_ms":5000}`)
		case "GET /v1/projects/pr-1/members/mb-1/previews/3000?machine=" + machine:
			conn, rw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			fmt.Fprint(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
			if _, err := http.ReadRequest(rw.Reader); err == nil {
				fmt.Fprint(conn, "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nhello")
			}
		default:
			w.WriteHeader(503)
			fmt.Fprint(w, `{"code":"offline","message":"the Machine is offline"}`)
		}
	})
	d, cookie := pairBrowser(t, s)
	device.Store(d.ID)
	const path = "/v1/projects/pr-1/members/mb-1/previews"
	call(t, s, nil, "POST", path, `{"port":3000}`, "401 signed_out")
	for _, body := range []string{``, `{}`, `{"port":0}`, `{"port":65536}`, `{"port":80,"machine":"anything"}`} {
		call(t, s, cookie, "POST", path, body, "400 invalid")
	}
	call(t, s, cookie, "POST", "/v1/projects/pr-1/members/mb-2/previews", `{"port":3000}`, "503 offline")
	call(t, s, cookie, "POST", "/v1/projects/..%2f..%2foperator/members/mb-1/previews", `{"port":3000}`, "503 offline")
	ticket := decode[previews.Ticket](t, call(t, s, cookie, "POST", path, `{"port":3000}`, "200"))

	ask := func(host, query string, want int) {
		t.Helper()
		r := httptest.NewRequest("GET", "/preview-allowed?domain="+query, nil)
		r.Host = host
		w := httptest.NewRecorder()
		if s.ServeHTTP(w, r); w.Code != want {
			t.Errorf("%s about %s: %d", host, query, w.Code)
		}
	}
	name := strings.TrimPrefix(ticket.Origin, "https://")
	ask("127.0.0.1:8788", name, 204)
	ask("127.0.0.1:8788", "x"+name, 403)
	ask("projects.example.test", name, 404) // Nobody outside can ask.
	ask(name, name, 401)
	ask("other.test", name, 421)

	r := httptest.NewRequest("POST", ticket.Origin+previews.Exchange, strings.NewReader(ticket.Ticket))
	r.Header.Set("Origin", origin)
	w := httptest.NewRecorder()
	if s.ServeHTTP(w, r); w.Code != 204 {
		t.Fatal(w.Code, w.Body)
	}
	r = httptest.NewRequest("GET", ticket.Origin+"/api/session", nil)
	r.AddCookie(w.Result().Cookies()[0])
	w = httptest.NewRecorder()
	if s.ServeHTTP(w, r); w.Code != 200 || w.Body.String() != "hello" {
		t.Fatal(w.Code, w.Body)
	}
	// The cookie of a preview does not open Gateway, nor the other way round.
	r = httptest.NewRequest("GET", ticket.Origin+"/", nil)
	r.AddCookie(cookie)
	w = httptest.NewRecorder()
	if s.ServeHTTP(w, r); w.Code != 401 {
		t.Fatal(w.Code)
	}
}

// live returns a Gateway on a real address, for what needs connections.
func live(t *testing.T, core http.HandlerFunc) (*Server, string) {
	t.Helper()
	srv := httptest.NewUnstartedServer(nil)
	s := testServer(t, "http://"+srv.Listener.Addr().String(), core)
	srv.Config.Handler = s
	srv.Config.ReadTimeout = 300 * time.Millisecond // Streams must outlive it.
	srv.Start()
	t.Cleanup(srv.Close)
	go s.Run(t.Context())
	return s, srv.Listener.Addr().String()
}

// echo is a stand-in for a terminal in Core: it upgrades and returns every line.
func echo(w http.ResponseWriter) (ended error) {
	conn, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return err
	}
	defer conn.Close()
	fmt.Fprint(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	for {
		line, err := rw.ReadString('\n')
		if err != nil {
			return err
		}
		fmt.Fprint(conn, line)
	}
}

// Removing a device ends its terminal, its streams and its slow requests at both
// ends. Then Core drops what was pending. Other browsers notice nothing.
func TestRemovalEndsEverything(t *testing.T) {
	ended := make(chan string, 10)
	var open atomic.Int32
	clients := make(chan string, 10)
	s, address := live(t, func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, "/v1/clients/"); ok && r.Method == "DELETE" {
			clients <- id
			w.WriteHeader(204)
			return
		}
		who := r.Header.Get(api.ClientHeader) + r.URL.Path
		open.Add(1)
		if r.URL.Path == "/v1/terminal" {
			_ = echo(w)
		} else {
			if r.URL.Path == "/v1/open/stream" {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: hello\n\n")
				_ = http.NewResponseController(w).Flush()
			}
			<-r.Context().Done()
		}
		open.Add(-1)
		ended <- who
	})
	removed, first := pairBrowser(t, s)
	_, second := pairBrowser(t, s)

	dial := func(cookie *http.Cookie, path, header string) (net.Conn, *bufio.Reader) {
		t.Helper()
		conn, err := net.Dial("tcp", address)
		check(t, err)
		t.Cleanup(func() { conn.Close() })
		check(t, conn.SetDeadline(time.Now().Add(10*time.Second)))
		fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nCookie: %s=%s\r\nOrigin: http://%s\r\n%s\r\n", path, address, cookie.Name, cookie.Value, address, header)
		return conn, bufio.NewReader(conn)
	}
	upTo := func(r *bufio.Reader, text string) {
		t.Helper()
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				t.Fatalf("waiting for %q: %v", text, err)
			}
			if strings.TrimSpace(line) == text {
				return
			}
		}
	}
	const upgrade = "Connection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: eA==\r\n"
	terminal, terminalOut := dial(first, "/v1/terminal", upgrade)
	other, otherOut := dial(second, "/v1/terminal", upgrade)
	upTo(terminalOut, "Upgrade: websocket")
	upTo(otherOut, "Upgrade: websocket")
	_, stream := dial(first, "/v1/open/stream", "")
	upTo(stream, "data: hello")
	_, events := dial(first, "/api/devices/events", "")
	upTo(events, "id: "+removed.ID)
	upTo(events, "data: changed")
	_, slow := dial(first, "/v1/open/slow", "")

	time.Sleep(400 * time.Millisecond) // Longer than the time limit of the HTTP server.
	fmt.Fprint(terminal, "ls\n")
	upTo(terminalOut, "ls")
	if n := open.Load(); n != 4 {
		t.Fatalf("%d requests are open in Core", n)
	}

	call(t, s, second, "DELETE", "/api/devices/"+removed.ID, "", "204")
	upTo(events, "data: signed_out")
	upTo(slow, "HTTP/1.1 401 Unauthorized")
	for what, r := range map[string]*bufio.Reader{"terminal": terminalOut, "stream": stream, "events": events} {
		if _, err := io.Copy(io.Discard, r); errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("the %s is still open", what)
		}
	}
	for range 3 {
		if who := <-ended; !strings.HasPrefix(who, removed.ID) {
			t.Errorf("%s ended too", who)
		}
	}
	if id := <-clients; id != removed.ID {
		t.Errorf("dropped %s", id)
	}
	fmt.Fprint(other, "still here\n")
	upTo(otherOut, "still here")
}

// Only WebSockets may take over a connection to Core.
func TestOtherUpgrades(t *testing.T) {
	s := testServer(t, origin, noCore)
	_, cookie := pairBrowser(t, s)
	r := request(s, cookie, "GET", "/v1/terminal", "")
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "h2c")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	expect(t, "upgrade", w, "400 invalid")
}

func TestCoreConnectionPooling(t *testing.T) {
	dir, err := os.MkdirTemp("", "gwpool")
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	st, err := state.Open(dir)
	check(t, err)
	t.Cleanup(func() { check(t, st.Close()) })

	const burst = 16
	var arrived atomic.Int32
	var gateMu sync.Mutex
	gate := make(chan struct{})

	sock := filepath.Join(dir, "client.sock")
	rawLn, err := net.Listen("unix", sock)
	check(t, err)
	ln := &countingListener{Listener: rawLn}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gateMu.Lock()
		g := gate
		if arrived.Add(1) == burst {
			arrived.Store(0)
			gate = make(chan struct{})
			close(g)
		}
		gateMu.Unlock()
		<-g
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)

	s, err := build(Config{Origin: origin, Core: sock, DB: st.DB}, testRoutes)
	check(t, err)
	t.Cleanup(func() { check(t, s.Close()) })
	key, err := s.devices.NewKey("")
	check(t, err)
	_, token, err := s.devices.Pair(key.Key, "Laptop")
	check(t, err)
	cookie := &http.Cookie{Name: s.cookieName(), Value: token}

	runBurst := func() {
		var wg sync.WaitGroup
		wg.Add(burst)
		for range burst {
			go func() {
				defer wg.Done()
				w := httptest.NewRecorder()
				s.ServeHTTP(w, request(s, cookie, "GET", "/v1/open/1", ""))
				if w.Code != http.StatusOK {
					t.Errorf("status = %d", w.Code)
				}
			}()
		}
		wg.Wait()
	}

	runBurst()
	afterFirst := ln.accepts.Load()
	if afterFirst != burst {
		t.Fatalf("first burst accepts = %d, want %d", afterFirst, burst)
	}
	runBurst()
	if got := ln.accepts.Load() - afterFirst; got != 0 {
		t.Fatalf("second burst opened %d new connections, want 0 (all %d should be pooled)", got, burst)
	}
}
