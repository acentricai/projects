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
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/linktest"
)

// deskMachine has real loopback ports and terminals that repeat their input.
type deskMachine struct {
	linktest.Machine
	mu        sync.Mutex
	terminals map[link.TerminalID]*deskTerminal
	opened    []link.TerminalOptions
}

func (m *deskMachine) ListPorts(context.Context) ([]link.Port, error) {
	return []link.Port{{Number: 80}, {Number: 80, Process: "web"}, {Number: 0}, {Number: 443, Process: "tls"}}, nil
}

func (m *deskMachine) DialLoopback(ctx context.Context, port uint16) (net.Conn, error) {
	conn, err := new(net.Dialer).DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, link.ErrNotFound
	}
	return conn, nil
}

func (m *deskMachine) ListTerminals(context.Context) (out []link.TerminalInfo, _ error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for t, d := range m.terminals {
		out = append(out, link.TerminalInfo{ID: t, Attached: d.err() == nil, Cwd: "/work"})
	}
	return out, nil
}

func (m *deskMachine) OpenTerminal(_ context.Context, o link.TerminalOptions) (link.Terminal, error) {
	m.mu.Lock()
	m.opened = append(m.opened, o)
	t := link.TerminalID(fmt.Sprint("t", len(m.opened)))
	m.mu.Unlock()
	return m.attach(t), nil
}

func (m *deskMachine) AttachTerminal(_ context.Context, t link.TerminalID) (link.Terminal, error) {
	m.mu.Lock()
	old := m.terminals[t]
	m.mu.Unlock()
	if old == nil {
		return nil, link.ErrNotFound
	}
	old.Close()
	return m.attach(t), nil
}

func (m *deskMachine) attach(t link.TerminalID) *deskTerminal {
	r, w := io.Pipe()
	d := &deskTerminal{id: t, r: r, w: w}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.terminals == nil {
		m.terminals = map[link.TerminalID]*deskTerminal{}
	}
	m.terminals[t] = d
	return d
}

func (m *deskMachine) CloseTerminal(_ context.Context, t link.TerminalID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.terminals[t] == nil {
		return link.ErrNotFound
	}
	m.terminals[t].w.Close()
	delete(m.terminals, t)
	return nil
}

func (m *deskMachine) terminal(t link.TerminalID) *deskTerminal {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.terminals[t]
}

type deskTerminal struct {
	id     link.TerminalID
	r      *io.PipeReader
	w      *io.PipeWriter
	mu     sync.Mutex
	ended  error
	resize link.TerminalSize
}

func (d *deskTerminal) err() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.ended
}

func (d *deskTerminal) fail(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ended == nil {
		d.ended = err
		d.w.CloseWithError(err)
	}
}

func (d *deskTerminal) Info() link.TerminalInfo           { return link.TerminalInfo{ID: d.id} }
func (d *deskTerminal) Read(p []byte) (int, error)        { return d.r.Read(p) }
func (d *deskTerminal) Close() error                      { d.fail(link.ErrDetached); return nil }
func (d *deskTerminal) Wait(context.Context) (int, error) { return 7, nil }
func (d *deskTerminal) Write(p []byte) (int, error) {
	if string(p) == "exit" {
		d.w.Close()
		return len(p), nil
	}
	return d.w.Write(p)
}
func (d *deskTerminal) Resize(_ context.Context, s link.TerminalSize) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.resize = s
	return nil
}

type deskHosts map[id.Host]link.Machine

func (h deskHosts) Machine(host id.Host) (link.Machine, error) { return h[host], nil }
func (h deskHosts) Ready(host id.Host) (int64, bool)           { return 1, h[host].Info().Online }

// desk is Core with two Machines, of which the first belongs to the Manager.
type desk struct {
	t        *testing.T
	db       *store.DB
	log      *events.Log
	service  *machines.Service
	machine  [2]*deskMachine
	id       [2]id.Machine
	project  id.Project
	client   *http.Client // On client.sock.
	operator *http.Client

	mu       sync.Mutex
	assigned id.Machine
	problem  error
}

func newDesk(t *testing.T) *desk {
	t.Helper()
	d := &desk{t: t, log: events.New(), project: id.New[id.Project](), machine: [2]*deskMachine{new(deskMachine), new(deskMachine)}}
	d.db = storetest.Open(t, events.Schema, machines.Schema)
	h := deskHosts{"h-0": d.machine[0], "h-1": d.machine[1]}
	d.service = machines.New(d.db, d.log, h)
	check(t, d.db.Write(t.Context(), func(tx *store.Tx) (err error) {
		for i, host := range []id.Host{"h-0", "h-1"} {
			if d.id[i], err = d.service.Attach(tx, host); err != nil {
				return err
			}
		}
		return nil
	}))
	d.assigned = d.id[0]
	groups := []Handlers{
		Workspace(d.db, d.log, d.service, func(_ *store.Tx, p id.Project) (id.Machine, string, error) {
			d.mu.Lock()
			defer d.mu.Unlock()
			if p != d.project {
				return "", "", problem.NotFound.Errorf("no such project")
			}
			return d.assigned, "/work", d.problem
		}),
		MachineTerminals(d.service),
	}
	var routes []api.Route
	for _, r := range api.Routes {
		for _, g := range groups {
			if g[r.Pattern()] != nil {
				routes = append(routes, r)
			}
		}
	}
	s, err := build(routes, groups...)
	check(t, err)
	d.client, d.operator = start(t, s)
	return d
}

// assign changes the answer about the Manager, as a transaction of team would.
func (d *desk) assign(m id.Machine, err error) {
	d.t.Helper()
	d.mu.Lock()
	d.assigned, d.problem = m, err
	d.mu.Unlock()
	d.touch()
}

func (d *desk) touch() {
	d.t.Helper()
	check(d.t, d.db.Write(d.t.Context(), func(tx *store.Tx) error { return d.log.Touch(tx, events.Project, string(d.project)) }))
}

func (d *desk) path(rest string) string {
	return "/v1/projects/" + string(d.project) + "/manager/" + rest
}

// removable waits until nothing holds the Machine any more, and removes it.
func (d *desk) removable(m id.Machine) {
	d.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		err := d.db.Write(d.t.Context(), func(tx *store.Tx) error { return d.service.Remove(tx, m) })
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			d.t.Fatal(err)
		}
	}
}

func (d *desk) call(method, path, body string, want string) []byte {
	d.t.Helper()
	req, err := http.NewRequestWithContext(d.t.Context(), method, "http://core"+path, strings.NewReader(body))
	check(d.t, err)
	res, err := d.client.Do(req)
	check(d.t, err)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	check(d.t, err)
	got := fmt.Sprint(res.StatusCode)
	if res.StatusCode >= 400 {
		var e api.Error
		check(d.t, json.Unmarshal(data, &e))
		got = string(e.Code)
	}
	if got != want {
		d.t.Fatalf("%s %s: got %s, want %s: %s", method, path, got, want, data)
	}
	return data
}

type shell struct {
	t    *testing.T
	conn *websocket.Conn
}

func (d *desk) shell(c *http.Client, path, open string) *shell {
	d.t.Helper()
	conn, _, err := websocket.Dial(d.t.Context(), "ws://core"+path, &websocket.DialOptions{HTTPClient: c})
	check(d.t, err)
	d.t.Cleanup(func() { conn.CloseNow() })
	s := &shell{d.t, conn}
	s.send(websocket.MessageText, open)
	return s
}

func (s *shell) send(kind websocket.MessageType, text string) {
	s.t.Helper()
	check(s.t, s.conn.Write(s.t.Context(), kind, []byte(text)))
}

func (s *shell) want(text string) {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(s.t.Context(), 5*time.Second)
	defer cancel()
	_, data, err := s.conn.Read(ctx)
	if err != nil || string(data) != text {
		s.t.Fatalf("got %q, %v, want %q", data, err, text)
	}
}

func (s *shell) ends(want api.TerminalEnd) {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(s.t.Context(), 5*time.Second)
	defer cancel()
	_, data, err := s.conn.Read(ctx)
	var closed websocket.CloseError
	if !errors.As(err, &closed) || closed.Reason != string(want) {
		s.t.Fatalf("got %q, %v, want the end %q", data, err, want)
	}
}

func TestTerminal(t *testing.T) {
	d := newDesk(t)
	path := d.path("terminal")
	s := d.shell(d.client, path, `{"cols":90,"rows":30}`)
	s.want(`{"type":"ready","id":"t1"}`)
	if o := d.machine[0].opened[0]; o.Cwd != "/work" || o.Size != (link.TerminalSize{Cols: 90, Rows: 30}) || o.Command != "" {
		t.Fatal(o)
	}
	s.send(websocket.MessageBinary, "ls\n")
	s.want("ls\n")
	if got := d.call("GET", d.path("terminals"), "", "200"); string(got) != `[{"id":"t1","attached":true}]`+"\n" && string(got) != `[{"id":"t1","attached":true}]` {
		t.Fatalf("%s", got)
	}

	// Someone else takes over. The first one learns why.
	other := d.shell(d.client, path, `{"id":"t1","cols":20,"rows":10}`)
	other.want(`{"type":"ready","id":"t1"}`)
	s.ends(api.TerminalDetached)
	if got := d.machine[0].terminal("t1").resize; got != (link.TerminalSize{Cols: 20, Rows: 10}) {
		t.Fatal(got)
	}
	other.send(websocket.MessageText, `{"type":"resize","cols":40,"rows":20}`)
	other.send(websocket.MessageBinary, "x")
	other.want("x")
	if got := d.machine[0].terminal("t1").resize; got != (link.TerminalSize{Cols: 40, Rows: 20}) {
		t.Fatal(got)
	}

	// Leaving keeps the shell, and lets the Machine go.
	other.conn.CloseNow()
	again := d.shell(d.client, path, `{"id":"t1","cols":20,"rows":10}`)
	again.want(`{"type":"ready","id":"t1"}`)
	again.send(websocket.MessageBinary, "exit")
	again.want(`{"type":"exit","code":7}`)
	again.ends(api.TerminalExited)

	d.call("DELETE", d.path("terminals/t1"), "", "204")
	d.call("DELETE", d.path("terminals/t1"), "", "204") // Gone already.
	d.shell(d.client, path, `{"id":"t1","cols":20,"rows":10}`).ends(api.TerminalGone)
	d.assign("", problem.Busy.Errorf("starting"))
	d.shell(d.client, path, `{"cols":20,"rows":10}`).ends(api.TerminalBusy)
	d.removable(d.id[0])
}

func TestTerminalMessages(t *testing.T) {
	d := newDesk(t)
	path := d.path("terminal")
	for _, open := range []string{``, `{}`, `[]`, `{"cols":0,"rows":10}`, `{"cols":80,"rows":24,"command":"rm"}`, `{"cols":80,"rows":24} {}`} {
		d.shell(d.client, path, open).ends(api.TerminalInvalid)
	}
	if len(d.machine[0].opened) != 0 {
		t.Fatal("opened a terminal")
	}
	for _, bad := range []string{`{"type":"resize","cols":0,"rows":1}`, `{"type":"other","cols":1,"rows":1}`, `ls`} {
		s := d.shell(d.client, path, `{"cols":80,"rows":24}`)
		_, _, err := s.conn.Read(t.Context())
		check(t, err)
		s.send(websocket.MessageText, bad)
		s.ends(api.TerminalInvalid)
	}
	d.machine[0].SetOnline(false)
	d.shell(d.client, path, `{"cols":80,"rows":24}`).ends(api.TerminalUnavailable)
	d.call("GET", d.path("terminals"), "", "offline")
	d.call("GET", d.path("ports"), "", "offline")
}

func TestPortsAndErrors(t *testing.T) {
	d := newDesk(t)
	if got := strings.TrimSpace(string(d.call("GET", d.path("ports"), "", "200"))); got != `[{"port":80,"process":"web"},{"port":443,"process":"tls"}]` {
		t.Fatal(got)
	}
	d.call("GET", strings.Replace(d.path("ports"), string(d.project), string(id.New[id.Project]()), 1), "", "not_found")
	d.call("GET", "/v1/projects/x/manager/ports", "", "invalid")
	d.assign("", problem.Busy.Errorf("starting"))
	for _, path := range []string{"ports", "terminals"} {
		d.call("GET", d.path(path), "", "busy")
	}
}

func TestMachineTerminals(t *testing.T) {
	d := newDesk(t)
	path := "/v1/machines/" + string(d.id[1]) + "/terminal"
	s := d.shell(d.operator, path, `{"command":"top","cwd":"/tmp","env":{"A":"b"}}`)
	s.want(`{"type":"ready","id":"t1"}`)
	if o := d.machine[1].opened[0]; o.Command != "top" || o.Cwd != "/tmp" || o.Env["A"] != "b" {
		t.Fatal(o)
	}
	// A mistake neither starts a shell nor takes one over.
	for _, open := range []string{`{"id":""}`, `{"id":" "}`, `{"id":"t1","command":"top"}`, `{"id":"t1","cwd":"/"}`, `{"id":"t1","env":{}}`, `{"id":"t1","cols":80,"rows":24}`, `{"cols":80}`} {
		d.shell(d.operator, path, open).ends(api.TerminalInvalid)
	}
	s.send(websocket.MessageBinary, "still mine")
	s.want("still mine")
	if len(d.machine[1].opened) != 1 {
		t.Fatal("started another shell")
	}
	d.shell(d.operator, path, `{"id":"t1"}`).want(`{"type":"ready","id":"t1"}`)
	s.ends(api.TerminalDetached)
	d.call("GET", path+"s", "", "not_found") // Not on client.sock.
}

// pipes is a listener without a network, for simulated time.
type pipes chan net.Conn

func (p pipes) Accept() (net.Conn, error) {
	if c, ok := <-p; ok {
		return c, nil
	}
	return nil, net.ErrClosed
}
func (p pipes) Close() error   { return nil }
func (p pipes) Addr() net.Addr { return &net.UnixAddr{Name: "pipe"} }

// An operator has 15 seconds to say what to open, a browser 10.
func TestTerminalOpenLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mux := http.NewServeMux()
		for _, g := range []Handlers{Workspace(nil, nil, nil, nil), MachineTerminals(nil)} {
			for pattern, h := range g {
				mux.HandleFunc(pattern, h)
			}
		}
		ln := make(pipes)
		srv := &http.Server{Handler: mux}
		go srv.Serve(ln)
		defer func() { close(ln); srv.Close() }()
		client := &http.Client{Transport: &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
			near, far := net.Pipe()
			ln <- far
			return near, nil
		}}}
		for path, limit := range map[string]time.Duration{"/v1/projects/x/manager/terminal": 10 * time.Second, "/v1/machines/x/terminal": 15 * time.Second} {
			dial := func() *shell {
				conn, _, err := websocket.Dial(t.Context(), "ws://core"+path, &websocket.DialOptions{HTTPClient: client})
				check(t, err)
				return &shell{t, conn}
			}
			s := dial()
			time.Sleep(limit - time.Second)
			s.send(websocket.MessageText, `[]`)
			s.ends(api.TerminalInvalid)

			s, begin := dial(), time.Now()
			_, _, err := s.conn.Read(t.Context())
			if took := time.Since(begin); err == nil || took != limit {
				t.Errorf("%s: %v after %s", path, err, took)
			}
			s.conn.CloseNow()
		}
	})
}

// tunnel opens a preview connection by hand, as Gateway does.
func (d *desk) tunnel(port int, m id.Machine) (io.ReadWriteCloser, *bufio.Reader) {
	d.t.Helper()
	req, err := http.NewRequestWithContext(d.t.Context(), "GET", "http://core"+d.path(fmt.Sprintf("previews/%d?machine=%s", port, m)), nil)
	check(d.t, err)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "tcp")
	res, err := d.client.Do(req)
	check(d.t, err)
	if res.StatusCode != 101 {
		data, _ := io.ReadAll(res.Body)
		d.t.Fatal(res.Status, string(data))
	}
	conn := res.Body.(io.ReadWriteCloser)
	d.t.Cleanup(func() { conn.Close() })
	return conn, bufio.NewReader(conn)
}

func echoServer(t *testing.T) (port int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	check(t, err)
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				lines := bufio.NewScanner(conn)
				for lines.Scan() && lines.Text() != "bye" {
					fmt.Fprintln(conn, lines.Text())
				}
				fmt.Fprint(conn, "the end")
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestPreviewConnection(t *testing.T) {
	d := newDesk(t)
	port := echoServer(t)
	check1 := func(body, want string) []byte { t.Helper(); return d.call("POST", d.path("previews"), body, want) }
	var p api.Preview
	check(t, json.Unmarshal(check1(fmt.Sprintf(`{"port":%d}`, port), "200"), &p))
	if p.Machine != d.id[0] {
		t.Fatal(p)
	}
	check1(`{"port":0}`, "invalid")
	check1(`{"port":65536}`, "invalid")
	check1(`{"port":80,"machine":"x"}`, "invalid")
	check1(`{"port":1}`, "unavailable")

	conn, out := d.tunnel(port, p.Machine)
	fmt.Fprintln(conn, "hello")
	if line, err := out.ReadString('\n'); err != nil || line != "hello\n" {
		t.Fatal(line, err)
	}
	fmt.Fprintln(conn, "bye")
	if rest, err := io.ReadAll(out); err != nil || string(rest) != "the end" { // Nothing is cut off.
		t.Fatalf("%q %v", rest, err)
	}
	at := func(rest, want string) { t.Helper(); d.call("GET", d.path("previews/"+rest), "", want) }
	at(fmt.Sprintf("%d?machine=%s", port, p.Machine), "invalid") // Without an upgrade.
	at("0?machine="+string(p.Machine), "invalid")
	at(fmt.Sprint(port), "invalid")
}

// slowMachine answers on a port after delay.
type slowMachine struct {
	linktest.Machine
	delay time.Duration
}

// slowHosts need 20 seconds until the Machine can be used.
type slowHosts struct{ machine *slowMachine }

func (h slowHosts) Machine(id.Host) (link.Machine, error) {
	time.Sleep(20 * time.Second)
	return h.machine, nil
}
func (h slowHosts) Ready(id.Host) (int64, bool) { return 1, true }

func (m *slowMachine) DialLoopback(ctx context.Context, _ uint16) (net.Conn, error) {
	select {
	case <-time.After(m.delay):
		near, _ := net.Pipe()
		return near, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Asking the port has five seconds, without the time that the Machine needs to wake.
func TestPreviewTime(t *testing.T) {
	for _, c := range []struct {
		delay, took time.Duration
		want        string
	}{
		{2 * time.Second, 22 * time.Second, `"left_ms":3000`},
		{time.Minute, 25 * time.Second, `"code":"timeout"`},
	} {
		synctest.Test(t, func(t *testing.T) {
			log, hosts := events.New(), slowHosts{&slowMachine{delay: c.delay}}
			db := storetest.Open(t, events.Schema, machines.Schema)
			service := machines.New(db, log, hosts)
			var machine id.Machine
			check(t, db.Write(t.Context(), func(tx *store.Tx) (err error) { machine, err = service.Attach(tx, "h-0"); return err }))
			ws := &workspace{db, log, service, func(*store.Tx, id.Project) (id.Machine, string, error) { return machine, "/work", nil }}
			r := httptest.NewRequest("POST", "/", strings.NewReader(`{"port":3000}`))
			r.Header.Set("Content-Type", "application/json")
			r.SetPathValue("project", string(id.New[id.Project]()))
			w, begin := httptest.NewRecorder(), time.Now()
			ws.checkPreview(w, r)
			if took := time.Since(begin); took != c.took || !strings.Contains(w.Body.String(), c.want) {
				t.Error(took, w.Code, w.Body)
			}
		})
	}
}

// Whoever opens something on a Machine that cannot be used learns why.
func TestMachineNotReady(t *testing.T) {
	d := newDesk(t)
	for _, c := range []struct{ state, problem, issue, code, text string }{
		{"reserved", "", "", "busy", "still being set up"},
		{"provisioning", "", "", "busy", "still being set up"},
		{"setting_up", "", "", "busy", "still being set up"},
		{"provisioning", "boat", "", "offline", "could not be set up."},
		{"setting_up", "setup", "", "offline", "setup script failed"},
		{"restarting", "", "", "busy", "is restarting. Try again"},
		{"restarting", "", "restart_retry", "busy", "is restarting. Waiting for Boat"},
	} {
		check(t, d.db.Write(t.Context(), func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE machines SET state=?, problem=?, restart_issue=? WHERE id=?`, c.state, c.problem, c.issue, d.id[0])
			return err
		}))
		for _, answer := range [][]byte{
			d.call("GET", d.path("ports"), "", c.code),
			d.call("GET", d.path("terminals"), "", c.code),
			d.call("POST", d.path("previews"), `{"port":3000}`, c.code),
		} {
			if !strings.Contains(string(answer), c.text) {
				t.Errorf("%v: %s", c, answer)
			}
		}
		end := api.TerminalUnavailable
		if c.code == "busy" {
			end = api.TerminalBusy
		}
		d.shell(d.client, d.path("terminal"), `{"cols":80,"rows":24}`).ends(end)
	}

	// Set up, but it does not answer. That is not for want of a program on a port.
	for _, err := range []error{problem.Unavailable.Errorf("Machine is not answering."), context.DeadlineExceeded, link.ErrUnavailable} {
		if got := describe((&workspace{db: d.db, machines: d.service}).why(t.Context(), d.id[1], err)); got.Code != api.CodeOffline || got.Message == "" {
			t.Error(err, got)
		}
	}
}

// When the Manager gets another Machine, everything that is open on the old one
// ends, access to it is refused, and nothing holds it any more. Other changes do
// not matter.
func TestReassignment(t *testing.T) {
	d := newDesk(t)
	port := echoServer(t)
	s := d.shell(d.client, d.path("terminal"), `{"cols":80,"rows":24}`)
	s.want(`{"type":"ready","id":"t1"}`)
	conn, out := d.tunnel(port, d.id[0])
	for range 3 {
		d.touch()
	}
	s.send(websocket.MessageBinary, "still here")
	s.want("still here")
	fmt.Fprintln(conn, "still here")
	if line, err := out.ReadString('\n'); err != nil || line != "still here\n" {
		t.Fatal(line, err)
	}

	d.assign(d.id[1], nil)
	s.ends(api.TerminalReassigned)
	if rest, _ := io.ReadAll(out); len(rest) > 0 {
		t.Fatalf("%q", rest)
	}
	req, err := http.NewRequest("GET", "http://core"+d.path(fmt.Sprintf("previews/%d?machine=%s", port, d.id[0])), nil)
	check(t, err)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "tcp")
	res, err := d.client.Do(req)
	check(t, err)
	res.Body.Close()
	if res.StatusCode != 409 {
		t.Fatal(res.Status)
	}
	d.removable(d.id[0])

	s = d.shell(d.client, d.path("terminal"), `{"cols":80,"rows":24}`)
	s.want(`{"type":"ready","id":"t1"}`)
	if len(d.machine[1].opened) != 1 {
		t.Fatal("not on the new Machine")
	}
	// The project is removed.
	d.assign("", problem.NotFound.Errorf("no such project"))
	s.ends(api.TerminalReassigned)
	d.removable(d.id[1])
}
