package test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	_ "modernc.org/sqlite"

	"github.com/acentricai/projects/core/api"
)

// A shell on a real Host outlives the connection to it, and Core.
func TestTerminalOutlivesCore(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.shell = "/bin/sh"
	l.boot(t, "core")
	m := l.attach(t, l.install(t))
	l.crash(t)
	path := l.addProject(t, m) + "/terminal"
	l.boot(t, "core")
	l.waitForHost(t)

	connect := func(open string) *websocket.Conn {
		t.Helper()
		conn, _, err := websocket.Dial(t.Context(), "ws://core/v1"+path, &websocket.DialOptions{HTTPClient: onSocket(l.dir + "/client.sock")})
		check(t, err)
		t.Cleanup(func() { conn.CloseNow() })
		check(t, conn.Write(t.Context(), websocket.MessageText, []byte(open)))
		return conn
	}
	var seen strings.Builder
	until := func(conn *websocket.Conn, text string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		for seen.Reset(); !strings.Contains(seen.String(), text); {
			_, data, err := conn.Read(ctx)
			if err != nil {
				t.Fatalf("waiting for %q: %v after %q", text, err, seen.String())
			}
			seen.Write(data)
		}
	}
	first := connect(`{"cols":80,"rows":24}`)
	check(t, first.Write(t.Context(), websocket.MessageBinary, []byte(`stty -echo; echo u""p; while read -r l; do last="$last$l"; echo "got $last"; done`+"\n")))
	until(first, "up")
	check(t, first.Write(t.Context(), websocket.MessageBinary, []byte("a\n")))
	until(first, "got a")

	l.crash(t)
	l.boot(t, "core")
	l.waitForHost(t)
	var list []api.Terminal
	check(t, l.request(t, "GET", path+"s", "", nil, &list))
	if len(list) != 1 {
		t.Fatal(list)
	}
	again := connect(`{"id":"` + list[0].ID + `","cols":80,"rows":24}`)
	until(again, "got a") // From the scrollback.
	check(t, again.Write(t.Context(), websocket.MessageBinary, []byte("b\n")))
	until(again, "got ab")
	check(t, l.request(t, "DELETE", path+"s/"+list[0].ID, "", nil, nil))
	until(again, `"exit"`)
	check(t, l.request(t, "GET", path+"s", "", nil, &list))
	if len(list) != 0 {
		t.Fatal(list)
	}
}

// Typing on a Machine far away waits for the distance once, not once for every key.
func TestTypingFarAway(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.shell, l.distance = "/bin/sh", 100*time.Millisecond
	l.boot(t, "core")
	m := l.attach(t, l.install(t))
	l.crash(t)
	path := l.addProject(t, m) + "/terminal"
	l.boot(t, "core")
	l.waitForHost(t)
	conn, _, err := websocket.Dial(t.Context(), "ws://core/v1"+path, &websocket.DialOptions{HTTPClient: onSocket(l.dir + "/client.sock")})
	check(t, err)
	defer conn.CloseNow()
	check(t, conn.Write(t.Context(), websocket.MessageText, []byte(`{"cols":80,"rows":24}`)))
	send := func(text string) {
		t.Helper()
		check(t, conn.Write(t.Context(), websocket.MessageBinary, []byte(text)))
	}
	until := func(text string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		for seen := ""; !strings.Contains(seen, text); {
			_, data, err := conn.Read(ctx)
			if err != nil {
				t.Fatalf("waiting for %q: %v after %q", text, err, seen)
			}
			seen += string(data)
		}
	}
	until(`"ready"`)
	send(`PS1=ne""xt` + "\n")
	until("next")

	line := strings.Repeat("0123456789", 5)
	begin := time.Now()
	for _, key := range line {
		send(string(key))
	}
	until(line)
	if took := time.Since(begin); took < 200*time.Millisecond || took > 3*time.Second { // 50 keys, one after the other, take 10 seconds.
		t.Error(took)
	}
	send("\x03") // Drops the line.
	until("next")
	// The last command arrives although its sender leaves.
	check(t, conn.Write(t.Context(), websocket.MessageText, []byte(`{"type":"resize","cols":77,"rows":11}`)))
	for _, key := range "stty size > " + l.dir + "/size\n" {
		send(string(key))
	}
	check(t, conn.Close(websocket.StatusNormalClosure, ""))
	eventually(t, func() error {
		data, err := os.ReadFile(filepath.Join(l.dir, "size"))
		if err == nil && string(data) != "11 77\n" {
			err = fmt.Errorf("got %q", data)
		}
		return err
	})
}

// addProject gives a Machine to the Manager of a new project, and returns the path of
// this member. Core must be stopped.
func (l *lab) addProject(t *testing.T, m api.AttachedMachine) (path string) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(l.dir, "core.db"))
	check(t, err)
	defer db.Close()
	letters := strings.TrimPrefix(string(m.ID), "m-") // As good as any.
	project := "pr-" + letters
	for _, q := range []string{
		`INSERT INTO projects(id, name, timezone, created) VALUES('` + project + `', 'Test', 'UTC', 1)`,
		`INSERT INTO members(id, project, role, name, creator, machine, account, created) VALUES('mb-` + letters + `', '` + project + `', 'manager', 'Manager', 'human', '` + string(m.ID) + `', 'a-1', 1)`,
		`INSERT INTO agents(id, member, model, reasoning, persistent, instructions, cwd, created) VALUES('ag-` + letters + `', 'mb-` + letters + `', 'm', '', 0, '', '` + l.dir + `', 1)`,
	} {
		_, err := db.Exec(q)
		check(t, err)
	}
	return "/projects/" + project + "/members/mb-" + letters
}

// The routes for browsers reach the Machine of any member, also of an archived one.
func TestMemberMachine(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.shell = "/bin/sh" // This terminal needs a real shell, not the lab's /bin/false.
	l.boot(t, "core")
	m := l.attach(t, l.install(t))
	app := httptest.NewServer(http.NotFoundHandler())
	defer app.Close()
	port := app.Listener.Addr().(*net.TCPAddr).Port
	l.crash(t)
	path := l.addProject(t, m) + "/"
	db, err := sql.Open("sqlite", filepath.Join(l.dir, "core.db"))
	check(t, err)
	_, err = db.Exec(`UPDATE members SET role='member', archived=1`)
	check(t, errors.Join(err, db.Close()))
	l.boot(t, "core")
	l.waitForHost(t)

	var ports []api.Port
	check(t, l.request(t, "GET", path+"ports", "", nil, &ports))
	if !slices.ContainsFunc(ports, func(p api.Port) bool { return int(p.Port) == port }) {
		t.Fatalf("the member's listener is missing on port %d", port)
	}
	var preview api.Preview
	check(t, l.request(t, "POST", path+"previews", "", api.CheckPreview{Port: uint16(port)}, &preview))
	if preview.Machine != m.ID {
		t.Fatal(preview)
	}
	conn, _, err := websocket.Dial(t.Context(), "ws://core/v1"+path+"terminal", &websocket.DialOptions{HTTPClient: onSocket(filepath.Join(l.dir, "client.sock"))})
	check(t, err)
	defer conn.CloseNow()
	check(t, conn.Write(t.Context(), websocket.MessageText, []byte(`{"cols":80,"rows":24}`)))
	if _, data, err := conn.Read(t.Context()); err != nil || !strings.Contains(string(data), `"ready"`) {
		t.Fatal(string(data), err)
	}
}
