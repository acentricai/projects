package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// start serves both handlers on real sockets and returns a client for each.
func start(t *testing.T, s *Server) (gateway, operator *http.Client) {
	t.Helper()
	dir, err := os.MkdirTemp("", "api") // Shorter than t.TempDir, for the limit on socket paths.
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	clients := map[string]*http.Client{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 2)
	for name, h := range map[string]http.Handler{"gateway": s.Gateway, "operator": s.Operator} {
		path := filepath.Join(dir, name)
		ln, err := net.Listen("unix", path)
		check(t, err)
		go func() { done <- Serve(ctx, ln, h) }()
		clients[name] = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", path)
		}}}
	}
	t.Cleanup(func() {
		// A client can have dialed a connection that it never used. The server waits
		// for its first request, for as long as it waits for anything.
		for _, c := range clients {
			c.CloseIdleConnections()
		}
		cancel()
		for range clients {
			select {
			case err := <-done:
				check(t, err)
			case <-time.After(10 * time.Second):
				t.Error("did not stop")
			}
		}
	})
	return clients["gateway"], clients["operator"]
}

func get(t *testing.T, c *http.Client, method, path string, header ...string) (int, api.Error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, "http://core"+path, nil)
	check(t, err)
	if len(header) == 2 {
		req.Header.Set(header[0], header[1])
	}
	res, err := c.Do(req)
	check(t, err)
	defer res.Body.Close()
	var e api.Error
	if res.StatusCode >= 400 {
		check(t, json.NewDecoder(res.Body).Decode(&e))
	}
	return res.StatusCode, e
}

func TestAudiences(t *testing.T) {
	var routes []api.Route
	handlers := Handlers{}
	for _, a := range []api.Audience{api.Browser, api.Front, api.Operator} {
		r := api.Route{Method: "GET", Path: "/v1/" + string(a), For: a}
		routes = append(routes, r)
		handlers[r.Pattern()] = func(w http.ResponseWriter, r *http.Request) { reply(w, r, nil, nil) }
	}
	s, err := build(routes, handlers)
	check(t, err)
	gateway, operator := start(t, s)
	for _, r := range routes {
		want := 204
		if r.For == api.Operator {
			want = 404
		}
		if got, _ := get(t, gateway, "GET", r.Path); got != want {
			t.Errorf("Gateway gets %d for %s", got, r.Path)
		}
		if got, _ := get(t, operator, "GET", r.Path); got != 204 {
			t.Errorf("operator.sock answers %d for %s", got, r.Path)
		}
	}
}

// A more specific route wins over the wildcard of another audience, for
// both. For Gateway an operator route then does not exist.
func TestAudiencesOfOverlappingRoutes(t *testing.T) {
	routes := []api.Route{
		{Method: "GET", Path: "/v1/things/{id}", For: api.Browser},
		{Method: "GET", Path: "/v1/things/front", For: api.Front},
		{Method: "GET", Path: "/v1/things/operator", For: api.Operator},
	}
	handlers := Handlers{}
	for _, r := range routes {
		handlers[r.Pattern()] = func(w http.ResponseWriter, req *http.Request) {
			fail(w, req, problem.Conflict.Errorf("%s", r.For)) // Says which handler was chosen.
		}
	}
	s, err := build(routes, handlers)
	check(t, err)
	gateway, operator := start(t, s)
	for path, want := range map[string]struct{ gateway, operator string }{
		"/v1/things/a":          {"browser", "browser"},
		"/v1/things/front":      {"front", "front"},
		"/v1/things/operator":   {"no such route", "operator"},
		"/v1/things/%6fperator": {"no such route", "operator"},
	} {
		if _, e := get(t, gateway, "GET", path); e.Message != want.gateway {
			t.Errorf("Gateway gets %s with %q", path, e.Message)
		}
		if _, e := get(t, operator, "GET", path); e.Message != want.operator {
			t.Errorf("operator.sock answers %s with %q", path, e.Message)
		}
	}
}

func TestBuildRejects(t *testing.T) {
	h := func(http.ResponseWriter, *http.Request) {}
	route := api.Route{Method: "GET", Path: "/v1/x", For: api.Browser}
	group := Handlers{route.Pattern(): h}
	for why, f := range map[string]func() (*Server, error){
		"has no audience": func() (*Server, error) { return build([]api.Route{{Method: "GET", Path: "/v1/x"}}, group) },
		"has no handler":  func() (*Server, error) { return build([]api.Route{route}) },
		"two handlers":    func() (*Server, error) { return build([]api.Route{route}, group, group) },
		"not listed in":   func() (*Server, error) { return build(nil, group) },
	} {
		if _, err := f(); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: %v", why, err)
		}
	}
}

func TestRequestKeyIsRequired(t *testing.T) {
	r := api.Route{Method: "POST", Path: "/v1/x", For: api.Browser, Key: true}
	s, err := build([]api.Route{r}, Handlers{r.Pattern(): func(w http.ResponseWriter, r *http.Request) { reply(w, r, nil, nil) }})
	check(t, err)
	client, _ := start(t, s)
	if code, e := get(t, client, "POST", "/v1/x"); code != 400 || e.Code != api.CodeInvalid {
		t.Fatal(code, e)
	}
	if code, _ := get(t, client, "POST", "/v1/x", api.KeyHeader, "k"); code != 204 {
		t.Fatal(code)
	}
}

func TestErrors(t *testing.T) {
	for _, c := range []struct {
		err  error
		want api.Error
	}{
		{problem.NotFound.Errorf("no such member"), api.Error{Code: api.CodeNotFound, Message: "no such member"}},
		{fmt.Errorf("reading /var/secret: %w", link.ErrOffline), api.Error{Code: api.CodeOffline, Message: "the Machine is offline"}},
		{fmt.Errorf("x: %w", context.DeadlineExceeded), api.Error{Code: api.CodeTimeout, Message: "this took too long"}},
		{errors.New("open /var/secret: permission denied"), api.Error{Code: api.CodeInternal, Message: "internal error"}},
	} {
		if got := describe(c.err); got != c.want {
			t.Errorf("%v: %+v", c.err, got)
		}
	}
	for _, k := range []problem.Kind{problem.Invalid, problem.Denied, problem.NotFound, problem.Conflict, problem.TooLarge, problem.Busy, problem.Offline, problem.Unavailable} {
		if statuses[api.ErrorCode(k)] == 0 {
			t.Error("not an error code of the API:", k)
		}
	}
}

func TestDecode(t *testing.T) {
	for body, want := range map[string]error{
		`{"a":1}`: nil, `{"a":1} `: nil, ``: problem.Invalid, `{"b":1}`: problem.Invalid, `{"a":1}{}`: problem.Invalid, `{"a":1,"a":2}`: problem.Invalid,
		`{"a":1}` + strings.Repeat(" ", maxBody): problem.TooLarge,
	} {
		r, err := http.NewRequest("POST", "/", io.NopCloser(strings.NewReader(body)))
		check(t, err)
		if err := decode(nil, r, new(struct {
			A int `json:"a"`
		})); !errors.Is(err, want) {
			t.Errorf("%.20q: %v", body, err)
		}
	}
}

func TestReply(t *testing.T) {
	w := httptest.NewRecorder()
	reply(w, httptest.NewRequest("GET", "/", nil), struct {
		List []string       `json:"list"`
		Map  map[string]int `json:"map"`
	}{}, nil)
	if got := strings.TrimSpace(w.Body.String()); got != `{"list":[],"map":{}}` || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(got, w.Header())
	}
}

func TestObjectKinds(t *testing.T) {
	for a, b := range map[events.Kind]api.ObjectKind{
		events.Account: api.ObjectAccount, events.GitHub: api.ObjectGitHub, events.Machine: api.ObjectMachine,
		events.Member: api.ObjectMember, events.Owner: api.ObjectOwner, events.Project: api.ObjectProject,
	} {
		if string(a) != string(b) {
			t.Error(a, b)
		}
	}
}

// stream is one connection of a client that remembers the last number.
type stream struct {
	lines *bufio.Scanner
	close func() error
	start int64
}

func connect(t *testing.T, c *http.Client, last string) *stream {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "GET", "http://core/v1/changes", nil)
	check(t, err)
	if last != "" {
		req.Header.Set("Last-Event-ID", last)
	}
	res, err := c.Do(req)
	check(t, err)
	t.Cleanup(func() { res.Body.Close() })
	s := &stream{lines: bufio.NewScanner(res.Body), close: res.Body.Close}
	var first api.ChangesStart
	if name := s.next(t, &first); name != "start" {
		t.Fatal("the first event is", name)
	}
	s.start = first.Number
	return s
}

func (s *stream) next(t *testing.T, into any) (name string) {
	t.Helper()
	for s.lines.Scan() {
		if v, ok := strings.CutPrefix(s.lines.Text(), "event: "); ok {
			name = v
		}
		if v, ok := strings.CutPrefix(s.lines.Text(), "data: "); ok {
			check(t, json.Unmarshal([]byte(v), into))
			return name
		}
	}
	t.Fatal("the stream ended", s.lines.Err())
	return ""
}

func TestChanges(t *testing.T) {
	db := storetest.Open(t, events.Schema)
	log := events.New()
	s, err := build([]api.Route{{Method: "GET", Path: "/v1/changes", For: api.Browser, Events: api.Change{}}}, Changes(db, log))
	check(t, err)
	client, _ := start(t, s)
	touch := func(ids ...string) {
		t.Helper()
		check(t, db.Write(t.Context(), func(tx *store.Tx) error {
			var errs []error
			for _, id := range ids {
				errs = append(errs, log.Touch(tx, events.Member, id))
			}
			return errors.Join(errs...)
		}))
	}
	read := func(s *stream, want ...string) (last int64) {
		t.Helper()
		for _, id := range want {
			var c api.Change
			if name := s.next(t, &c); name != "" || c.ID != id || c.Kind != api.ObjectMember || c.Number <= last {
				t.Fatalf("expected %s, got %q %+v", id, name, c)
			}
			last = c.Number
		}
		return last
	}

	touch("before")
	a := connect(t, client, "")
	if a.start != 1 {
		t.Fatal("a new client starts at", a.start)
	}
	touch("a", "b")
	last := read(a, "a", "b")
	check(t, a.close())
	touch("c", "d", "e")
	touch("a", "c") // The changes made while away, each object once.
	b := connect(t, client, fmt.Sprint(last))
	if b.start != last {
		t.Fatal("did not continue from", last)
	}
	read(b, "d", "e", "a", "c")
	touch("later")
	read(b, "later")

	// Member changes and hints carry their project.
	check(t, db.Write(t.Context(), func(tx *store.Tx) error { return log.TouchMember(tx, "pr-1", "mb-1") }))
	var scoped api.Change
	if name := b.next(t, &scoped); name != "" || scoped != (api.Change{Number: 10, Kind: api.ObjectMember, ID: "mb-1", Project: "pr-1"}) {
		t.Fatalf("got %q %+v", name, scoped)
	}

	// What is not stored comes without a new number, and the next change still has one.
	log.HintMember("pr-1", "phase")
	var hint api.Change
	if name := b.next(t, &hint); name != "" || hint != (api.Change{Number: 10, Kind: api.ObjectMember, ID: "phase", Project: "pr-1"}) {
		t.Fatalf("got %q %+v", name, hint)
	}

	// A client that knows a number this database never gave must start over.
	if c := connect(t, client, "1000"); c.start != 10 {
		t.Fatal("started at", c.start)
	}
	if code, _ := get(t, client, "GET", "/v1/changes?after=x"); code != 400 {
		t.Fatal(code)
	}

	// More than one page.
	var many []string
	for i := range changesPage + 10 {
		many = append(many, fmt.Sprintf("m%d", i))
	}
	touch(many...)
	read(connect(t, client, "10"), many...)
}
