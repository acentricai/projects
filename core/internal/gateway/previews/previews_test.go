package previews

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/gateway/internal/devices"
	"github.com/acentricai/projects/gateway/internal/state"
)

const origin = "https://projects.example.test"

// Ben and Bob are in the same project.
var ada, ben, bob = Member{"pr-a", "mb-ada"}, Member{"pr-b", "mb-ben"}, Member{"pr-b", "mb-bob"}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// fakeCore knows the Machine of each member. Every port leads to app.
type fakeCore struct {
	mu       sync.Mutex
	machines map[Member]string
	app      http.Handler
	left     time.Duration
	refuses  *Refusal // Every connection.
	dials    int
}

func (c *fakeCore) CheckPreview(_ context.Context, _ string, m Member, port uint16) (string, time.Duration, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if port == 1 {
		return "", 0, &Refusal{503, api.CodeUnavailable, "nothing listens on port 1"}
	}
	return c.machines[m], c.left, nil
}

func (c *fakeCore) ConnectPreview(_ context.Context, _ string, m Member, machine string, _ uint16) (net.Conn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refuses != nil {
		return nil, c.refuses
	}
	if c.machines[m] != machine {
		return nil, &Refusal{409, api.CodeConflict, "the member has another Machine now"}
	}
	c.dials++
	near, far := net.Pipe()
	srv := &http.Server{Handler: c.app}
	go srv.Serve(&oneConn{conn: far, done: make(chan struct{})})
	return near, nil
}

func (c *fakeCore) assign(m Member, machine string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.machines[m] = machine
}

type oneConn struct {
	conn net.Conn
	done chan struct{}
}

func (l *oneConn) Accept() (net.Conn, error) {
	if c := l.conn; c != nil {
		l.conn = nil
		return c, nil
	}
	return nil, net.ErrClosed // Connections that were accepted go on.
}
func (l *oneConn) Close() error   { return nil }
func (l *oneConn) Addr() net.Addr { return &net.UnixAddr{} }

type fixture struct {
	*Previews
	t      *testing.T
	core   *fakeCore
	device devices.Device
}

func newFixture(t *testing.T, address string, app http.HandlerFunc) *fixture {
	t.Helper()
	dir := t.TempDir()
	check(t, os.Chmod(dir, 0700))
	st, err := state.Open(dir)
	check(t, err)
	t.Cleanup(func() { st.Close() })
	d := devices.New(st.DB)
	u, err := url.Parse(address)
	check(t, err)
	f := &fixture{t: t, core: &fakeCore{machines: map[Member]string{ada: "m-1", ben: "m-2", bob: "m-4"}, app: app, left: 5 * time.Second}}
	f.Previews = New(st.DB, d, f.core, u, 0)
	f.device = f.pair()
	return f
}

func (f *fixture) pair() devices.Device {
	f.t.Helper()
	key, err := f.devices.NewKey("")
	check(f.t, err)
	v, _, err := f.devices.Pair(key.Key, "Laptop")
	check(f.t, err)
	return v
}

func (f *fixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	label, ok := f.Label(r.Host)
	if !ok {
		http.Error(w, "not a preview", http.StatusMisdirectedRequest)
		return
	}
	f.Serve(w, r, label)
}

func (f *fixture) do(want int, method, target string, header ...string) *http.Response {
	f.t.Helper()
	var body string
	r := httptest.NewRequest(method, target, nil)
	for i := 0; i < len(header); i += 2 {
		if header[i] == "body" {
			body = header[i+1]
			r.Body = io.NopCloser(strings.NewReader(body))
			continue
		}
		r.Header.Add(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	f.ServeHTTP(w, r)
	if w.Code != want {
		f.t.Fatalf("%s %s %q: got %d, want %d: %s", method, target, header, w.Code, want, w.Body)
	}
	return w.Result()
}

// open returns the origin of a preview and the cookie header that lets in.
func (f *fixture) open(m Member, port uint16) (at, cookie string) {
	f.t.Helper()
	ticket, err := f.Open(f.t.Context(), f.device.ID, m, port, "")
	check(f.t, err)
	res := f.do(204, "POST", ticket.Origin+Exchange, "Origin", f.origin.String(), "body", ticket.Ticket)
	c := res.Cookies()[0]
	return ticket.Origin, c.Name + "=" + c.Value
}

func TestAccess(t *testing.T) {
	f := newFixture(t, origin, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "hello from ", r.RequestURI) })
	if _, err := f.Open(t.Context(), f.device.ID, ada, 1, ""); err == nil {
		t.Fatal("nothing listens there")
	}
	ticket, err := f.Open(t.Context(), f.device.ID, ada, 3000, "")
	check(t, err)
	at, exchange := ticket.Origin, ticket.Origin+Exchange
	if !strings.HasSuffix(at, ".preview.projects.example.test") || !strings.HasPrefix(at, "https://p-") {
		t.Fatal(at)
	}

	// A certificate only while someone may come in, and only for this name.
	allowed := func(name string, want bool) {
		t.Helper()
		if ok, err := f.Allowed(t.Context(), name); err != nil || ok != want {
			t.Errorf("%s: %v %v", name, ok, err)
		}
	}
	name := strings.TrimPrefix(at, "https://")
	allowed(name, true)
	allowed("x."+name, false)
	allowed("other.preview.projects.example.test", false)
	allowed("projects.example.test", false)
	allowed("", false)

	f.do(401, "GET", at+"/")
	f.do(401, "GET", at+"/", "Cookie", "__Host-preview="+ticket.Ticket) // Not a cookie yet.
	f.do(403, "POST", exchange, "body", ticket.Ticket)
	f.do(403, "POST", exchange, "Origin", at, "body", ticket.Ticket)
	f.do(403, "POST", exchange, "Origin", "https://bad.example", "body", ticket.Ticket)
	f.do(403, "GET", exchange, "Origin", origin)
	f.do(403, "POST", exchange, "Origin", origin, "body", "guess")
	f.do(400, "POST", exchange, "Origin", origin, "body", strings.Repeat("x", 200))
	f.do(403, "POST", "https://p-other.preview.projects.example.test"+Exchange, "Origin", origin, "body", ticket.Ticket)
	res := f.do(204, "POST", exchange, "Origin", origin, "body", ticket.Ticket)
	c := res.Cookies()[0]
	if c.Name != "__Host-preview" || !c.Secure || !c.HttpOnly || c.Domain != "" || c.Path != "/" || c.SameSite != http.SameSiteStrictMode || c.MaxAge != 12*3600 || c.Value == ticket.Ticket {
		t.Fatal(c)
	}
	if h := res.Header; h.Get("Access-Control-Allow-Origin") != origin || h.Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatal(h)
	}
	f.do(403, "POST", exchange, "Origin", origin, "body", ticket.Ticket) // Once.

	cookie := "__Host-preview=" + c.Value
	res = f.do(200, "GET", at+"/a%2Fb?x=1;y&&z", "Cookie", cookie)
	if body, _ := io.ReadAll(res.Body); string(body) != "hello from /a%2Fb?x=1;y&&z" {
		t.Fatalf("%s", body)
	}
	f.do(200, "GET", at+"/preview-allowed", "Cookie", cookie) // Every other path belongs to the program.
	f.do(401, "GET", "https://p-other.preview.projects.example.test/", "Cookie", cookie)
	f.do(421, "GET", "https://preview.projects.example.test/", "Cookie", cookie)

	// Another port, project or Machine is another origin, and the same one is the same.
	again, _ := f.open(ada, 3000)
	port, _ := f.open(ada, 3001)
	project, _ := f.open(ben, 3000)
	if again != at || port == at || project == at {
		t.Fatal(at, again, port, project)
	}

	check(t, f.devices.Remove(f.device.ID))
	f.do(401, "GET", at+"/", "Cookie", cookie)
	allowed(name, false)
}

// A member gives up a Machine, and one of another project gets it. What
// was open leads nowhere, in both directions.
func TestBorrowedMachine(t *testing.T) {
	f := newFixture(t, origin, func(w http.ResponseWriter, r *http.Request) {})
	atA, a := f.open(ada, 3000)
	atB, b := f.open(ben, 3000)
	f.do(200, "GET", atA+"/", "Cookie", a)
	before := f.core.dials
	f.core.assign(ada, "m-3")
	f.core.assign(ben, "m-1")
	f.do(401, "GET", atA+"/", "Cookie", a)
	f.do(401, "GET", atB+"/", "Cookie", b)
	f.do(401, "GET", atB+"/", "Cookie", a)
	newB, cookie := f.open(ben, 3000)
	if newB == atA || newB == atB {
		t.Fatal("the origin was used before")
	}
	f.do(401, "GET", newB+"/", "Cookie", a)
	f.do(401, "GET", newB+"/", "Cookie", b)
	if f.core.dials != before {
		t.Fatal("a refused request reached a Machine")
	}
	f.do(200, "GET", newB+"/", "Cookie", cookie)
}

// Two members of a project serve something on the same port. Each has an origin of its
// own, and what lets a browser into one does not let it, or the page there, into the
// other.
func TestMembersApart(t *testing.T) {
	f := newFixture(t, origin, func(w http.ResponseWriter, r *http.Request) {})
	atBen, bens := f.open(ben, 3000)
	ticket, err := f.Open(t.Context(), f.device.ID, bob, 3000, "")
	check(t, err)
	if atBen == ticket.Origin {
		t.Fatal("both have the origin", atBen)
	}
	f.do(403, "POST", atBen+Exchange, "Origin", origin, "body", ticket.Ticket)
	atBob, bobs := f.open(bob, 3000)
	before := f.core.dials
	f.do(401, "GET", atBob+"/", "Cookie", bens)
	f.do(401, "GET", atBen+"/", "Cookie", bobs)
	// What a page of Ben's sends to Bob's, where the browser adds Bob's cookie.
	f.do(403, "POST", atBob+"/", "Cookie", bobs, "Origin", atBen, "Sec-Fetch-Site", "same-site")
	f.do(403, "GET", atBob+"/", "Cookie", bobs, "Sec-Fetch-Site", "same-site", "Sec-Fetch-Dest", "script")
	f.do(403, "GET", atBob+"/", "Cookie", bobs, "Origin", atBen, "Sec-Fetch-Site", "same-site", "Connection", "Upgrade", "Upgrade", "websocket")
	if f.core.dials != before {
		t.Fatal("a refused request reached a Machine")
	}

	// Bob is deleted. That does not touch Ben's.
	f.core.assign(bob, "")
	f.do(401, "GET", atBob+"/", "Cookie", bobs)
	f.do(200, "GET", atBen+"/", "Cookie", bens)

	// The release before did not note the member.
	_, err = f.db.Exec(`UPDATE previews SET member=''`)
	check(t, err)
	f.do(401, "GET", atBen+"/", "Cookie", bens)
}

func TestRequestsFromElsewhere(t *testing.T) {
	f := newFixture(t, origin, func(w http.ResponseWriter, r *http.Request) {})
	at, cookie := f.open(ada, 3000)
	send := func(want int, method string, header ...string) {
		t.Helper()
		f.do(want, method, at+"/", append(header, "Cookie", cookie)...)
	}
	send(200, "GET")
	send(200, "POST", "Origin", at, "Sec-Fetch-Site", "same-origin")
	send(200, "POST", "Origin", "null", "Sec-Fetch-Site", "same-origin") // A form of a page with no-referrer.
	send(403, "POST", "Origin", "null", "Sec-Fetch-Site", "cross-site")
	send(403, "POST", "Origin", "null")
	send(403, "POST", "Origin", origin)
	send(403, "GET", "Origin", origin, "Sec-Fetch-Site", "same-site", "Sec-Fetch-Dest", "iframe")
	send(403, "POST", "Origin", "https://p-other.preview.projects.example.test")

	send(200, "GET", "Sec-Fetch-Site", "same-site", "Sec-Fetch-Dest", "iframe")
	send(200, "GET", "Sec-Fetch-Site", "none", "Sec-Fetch-Dest", "document")
	send(403, "POST", "Sec-Fetch-Site", "same-site", "Sec-Fetch-Dest", "iframe")
	send(403, "GET", "Sec-Fetch-Site", "same-site", "Sec-Fetch-Dest", "image")
	send(403, "GET", "Sec-Fetch-Site", "same-site", "Sec-Fetch-Dest", "script")
	send(403, "GET", "Sec-Fetch-Site", "cross-site", "Sec-Fetch-Dest", "document")
	send(403, "GET", "Sec-Fetch-Site", "surprise", "Sec-Fetch-Dest", "iframe")

	// The real names.
	send(403, "GET", "Service-Worker", "script", "Sec-Fetch-Site", "same-origin")
	send(403, "GET", "Sec-Fetch-Dest", "serviceworker", "Sec-Fetch-Site", "same-origin")
	send(200, "GET", "Sec-Fetch-Dest", "worker", "Sec-Fetch-Site", "same-origin")

	send(403, "GET", "Connection", "Upgrade", "Upgrade", "h2c")
	r := httptest.NewRequest("GET", at+"/", nil)
	r.Method = "CONNECT"
	r.Header.Set("Cookie", cookie)
	w := httptest.NewRecorder()
	if f.ServeHTTP(w, r); w.Code != 403 {
		t.Error("CONNECT", w.Code)
	}
}

func TestHeaders(t *testing.T) {
	seen := make(chan *http.Request, 1)
	f := newFixture(t, origin, func(w http.ResponseWriter, r *http.Request) {
		seen <- r
		h := w.Header()
		for _, c := range []string{"__Host-preview=x; Secure; Path=/", "__Host-projects=x; Secure; Path=/", "projects-dev=x", "=__Host-preview=x",
			"app=1; Domain=preview.projects.example.test; Path=/a; HttpOnly", "theme=dark"} {
			h.Add("Set-Cookie", c)
		}
		h.Set("Clear-Site-Data", `"cookies"`)
		h.Set("Strict-Transport-Security", "max-age=1; includeSubDomains")
		h.Set("Alt-Svc", `h3=":443"`)
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cache-Control", "public, max-age=1000")
		h.Set("Content-Security-Policy", "default-src 'self'")
		h.Set("X-App", "kept")
	})
	at, cookie := f.open(ada, 3000)
	res := f.do(200, "POST", at+"/", "Cookie", `a=1; `+cookie+`;__Host-projects=session ; projects-dev=x; b="2 3"`, "Cookie", cookie, "Origin", at, "Sec-Fetch-Site", "same-origin",
		"X-Forwarded-For", "1.2.3.4", "X-Forwarded-Port", "443", "X-Forwarded-Anything", "x", "X-Real-Ip", "1.2.3.4", "Forwarded", "for=1.2.3.4", "Via", "caddy", "X-Requested-With", "app")
	r := <-seen
	if got := r.Header.Values("Cookie"); len(got) != 1 || got[0] != `a=1; b="2 3"` {
		t.Errorf("the program got %q", got)
	}
	if r.Host != "127.0.0.1:3000" || r.Header.Get("Origin") != "http://127.0.0.1:3000" || r.Header.Get("X-Requested-With") != "app" {
		t.Error(r.Host, r.Header)
	}
	for name := range r.Header {
		if strings.HasPrefix(name, "X-Forwarded") || name == "Via" || name == "Forwarded" || name == "X-Real-Ip" {
			t.Error("the program got", name)
		}
	}
	h := res.Header
	if got := h.Values("Set-Cookie"); len(got) != 2 || got[0] != "app=1; Path=/a; HttpOnly" || got[1] != "theme=dark" {
		t.Errorf("the browser got %q", got)
	}
	for _, name := range []string{"Clear-Site-Data", "Strict-Transport-Security", "Alt-Svc", "X-Frame-Options"} {
		if h.Get(name) != "" {
			t.Error("the browser got", name)
		}
	}
	csp := h.Values("Content-Security-Policy")
	if h.Get("Cache-Control") != "no-store" || h.Get("X-App") != "kept" || len(csp) != 2 || csp[1] != "frame-ancestors 'self' "+origin {
		t.Error(h)
	}
}

func TestRedirects(t *testing.T) {
	const host = "p-x.preview.projects.example.test"
	for _, to := range []string{
		"http://local/identity", "//other.example/path", "//local/commands", "///local/identity", "https://projects.example.test/",
		"http://user@127.0.0.1:8080/foo", "http://127.0.0.1:8081/path", "http://localhost/", "javascript:alert(1)", "ftp://" + host + "/", `/\other.example`, "http://" + host + ":81/",
	} {
		if out, err := redirect(to, host, "8080"); err == nil {
			t.Errorf("%q became %q", to, out)
		}
	}
	for to, want := range map[string]string{
		"../hello": "../hello", "/project?x=1": "/project?x=1",
		"http://localhost:8080/foo": "https://" + host + "/foo",
		"//[::1]:8080/a%2Fb":        "https://" + host + "/a%2Fb",
		"http://" + host + "/a":     "https://" + host + "/a", // Never down to http.
		"https://" + host + "/a#b":  "https://" + host + "/a#b",
	} {
		if out, err := redirect(to, host, "8080"); err != nil || out != want {
			t.Errorf("%q became %q (%v)", to, out, err)
		}
	}
	if out, err := redirect("http://localhost/a", host, "80"); err != nil || out != "https://"+host+"/a" {
		t.Error(out, err)
	}

	f := newFixture(t, origin, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", r.URL.Query().Get("to"))
		w.WriteHeader(302)
	})
	at, cookie := f.open(ada, 3000)
	if got := f.do(302, "GET", at+"/?to=http://localhost:3000/next", "Cookie", cookie).Header.Get("Location"); got != at+"/next" {
		t.Error(got)
	}
	if res := f.do(502, "GET", at+"/?to=https://other.example/", "Cookie", cookie); res.Header.Get("Location") != "" {
		t.Error(res.Header)
	}
}

func TestExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, ended := make(chan struct{}), make(chan struct{})
		f := newFixture(t, origin, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/stream" {
				return
			}
			w.WriteHeader(200)
			_ = http.NewResponseController(w).Flush()
			close(started)
			<-r.Context().Done()
			close(ended)
		})
		late, err := f.Open(t.Context(), f.device.ID, ada, 3000, "")
		check(t, err)
		time.Sleep(ticketLife)
		f.do(403, "POST", late.Origin+Exchange, "Origin", origin, "body", late.Ticket)

		at, cookie := f.open(ada, 3000)
		begin := time.Now()
		go func() {
			defer func() { _ = recover() }() // The proxy aborts an answer that is cut off.
			r := httptest.NewRequest("GET", at+"/stream", nil)
			r.Header.Set("Cookie", cookie)
			f.ServeHTTP(httptest.NewRecorder(), r)
		}()
		<-started
		time.Sleep(accessLife - time.Minute)
		f.do(200, "GET", at+"/", "Cookie", cookie)
		<-ended // What is open ends too.
		if took := time.Since(begin); took != accessLife {
			t.Error(took)
		}
		f.do(401, "GET", at+"/", "Cookie", cookie)

		// Looking at previews does not keep a device paired.
		for range 90*24/12 - 2 {
			_, cookie = f.open(ada, 3000)
			time.Sleep(accessLife - time.Minute)
			f.do(200, "GET", at+"/", "Cookie", cookie)
			time.Sleep(time.Minute)
		}
		_, cookie = f.open(ada, 3000)
		time.Sleep(devices.IdleLimit - time.Since(begin.Add(-ticketLife)))
		f.do(401, "GET", at+"/", "Cookie", cookie)
	})
}

// caddy takes HTTPS requests to the server at this address, which speaks HTTP.
type caddy string

func (c caddy) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme = "http"
	return (&http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "tcp", string(c))
	}}).RoundTrip(r)
}

// A WebSocket and a stream work, and end when the device is removed.
func TestRemovalEndsPreviews(t *testing.T) {
	srv := httptest.NewUnstartedServer(nil)
	ended := make(chan string, 2)
	f := newFixture(t, origin, func(w http.ResponseWriter, r *http.Request) {
		defer func() { ended <- r.URL.Path }()
		if r.URL.Path == "/events" {
			fmt.Fprintln(w, "first")
			_ = http.NewResponseController(w).Flush()
			<-r.Context().Done()
			return
		}
		conn, err := websocket.Accept(w, r, nil) // Compares Origin with Host.
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			kind, data, err := conn.Read(context.Background())
			if err != nil {
				return
			}
			_ = conn.Write(context.Background(), kind, data)
		}
	})
	srv.Config.Handler = f
	srv.Config.ReadTimeout = 200 * time.Millisecond // What is open must outlive it.
	srv.Start()
	defer srv.Close()
	at, cookie := f.open(ada, 3000)
	client := &http.Client{Transport: caddy(srv.Listener.Addr().String())}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, strings.Replace(at, "http", "ws", 1)+"/", &websocket.DialOptions{HTTPClient: client, HTTPHeader: http.Header{"Cookie": {cookie}, "Origin": {at}}})
	check(t, err)
	defer conn.CloseNow()
	r, err := http.NewRequestWithContext(ctx, "GET", at+"/events", nil)
	check(t, err)
	r.Header.Set("Cookie", cookie)
	res, err := client.Do(r)
	check(t, err)
	defer res.Body.Close()
	events := bufio.NewReader(res.Body)
	if line, err := events.ReadString('\n'); err != nil || line != "first\n" {
		t.Fatal(line, err)
	}
	time.Sleep(300 * time.Millisecond)
	check(t, conn.Write(ctx, websocket.MessageText, []byte("hello")))
	if _, data, err := conn.Read(ctx); err != nil || string(data) != "hello" {
		t.Fatal(string(data), err)
	}

	check(t, f.devices.Remove(f.device.ID))
	if _, _, err := conn.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("the WebSocket is still open", err)
	}
	if _, err := events.ReadString('\n'); err == nil || ctx.Err() != nil {
		t.Fatal("the stream is still open", err)
	}
	<-ended
	<-ended
}

func TestProblems(t *testing.T) {
	f := newFixture(t, origin, func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			fmt.Fprint(conn, "not HTTP at all\r\n\r\n")
			conn.Close()
		}
	})
	at, cookie := f.open(ada, 3000)
	res := f.do(502, "GET", at+"/", "Cookie", cookie)
	if h := res.Header; !strings.Contains(h.Get("Content-Security-Policy"), "default-src 'none'; frame-ancestors 'self' "+origin) || h.Get("Cache-Control") != "no-store" {
		t.Error(h)
	}

	for _, c := range []struct {
		status int
		code   api.ErrorCode
		want   int
	}{
		{503, api.CodeOffline, 503}, {429, api.CodeBusy, 503}, // The Machine cannot be used.
		{503, api.CodeUnavailable, 502}, {504, api.CodeTimeout, 502}, // The port does not answer.
	} {
		f.core.refuses = &Refusal{c.status, c.code, "a reason"}
		f.do(c.want, "GET", at+"/", "Cookie", cookie)
	}

	// Time that Core used up is not there for the ticket.
	var refusal *Refusal
	f.core.left = 0
	if ticket, err := f.Open(t.Context(), f.device.ID, ben, 3000, ""); !errors.As(err, &refusal) || refusal.Code != api.CodeTimeout || ticket.Ticket != "" {
		t.Error(ticket, err)
	}
	if ok, err := f.Allowed(t.Context(), label("pr-b", "m-2", 3000)+".preview.projects.example.test"); ok || err != nil {
		t.Error("a ticket was recorded", err)
	}

	for _, address := range []string{"http://127.0.0.1:8788", "http://localhost:8788", "https://192.0.2.1"} {
		local := newFixture(t, address, nil)
		if _, err := local.Open(t.Context(), local.device.ID, ada, 3000, ""); !errors.As(err, &refusal) || refusal.Code != api.CodeUnavailable {
			t.Error(address, err)
		}
	}
}
