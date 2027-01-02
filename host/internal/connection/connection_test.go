//go:build darwin || linux

package connection

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/acentricai/projects/host/internal/daemon"
	"github.com/acentricai/projects/host/internal/host"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/computer"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/remote"
	"github.com/acentricai/projects/internal/link/transport"
	"github.com/coder/websocket"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "connection" {
		if err := Command(context.Background(), os.Args[2:], os.Stdout); err != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "__serve" {
		port := os.Getenv("PORT")
		ln, err := net.Listen("tcp4", "127.0.0.1:"+port)
		if err != nil {
			os.Exit(1)
		}
		fmt.Print("ready")
		_ = http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, port) }))
		return
	}
	if handled, err := daemon.RunHelper(); handled {
		if err != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "__member" {
		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM)
		defer cancel()
		if err := RunMember(ctx, os.Args[2]); err != nil && !errors.Is(err, context.Canceled) {
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T, ctx context.Context, dir string) *Connection {
	t.Helper()
	c, err := Open(ctx, dir)
	check(t, err)
	t.Cleanup(func() { check(t, c.Close()) })
	return c
}

func core(t *testing.T) *identity.Identity {
	t.Helper()
	id, err := identity.Open(t.TempDir())
	check(t, err)
	return id
}

func start(t *testing.T, ctx context.Context, c *Connection, id *identity.Identity, ref string) *member {
	t.Helper()
	m, err := c.start(ctx, id.Peer(), computer.Start{Ref: computer.Ref(ref), Folder: os.Getenv("HOME")})
	check(t, err)
	if _, _, err = m.child.wait(ctx); err != nil {
		t.Fatal("waiting for Host:", err)
	}
	return m
}

func connect(t *testing.T, ctx context.Context, id *identity.Identity, reg host.Registration, socket string) *remote.Client {
	t.Helper()
	peer, err := identity.PeerFromKey(reg.PublicKey)
	check(t, err)
	check(t, id.TrustMachine(ctx, reg.ID, peer, "test"))
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", socket)
	}}
	ws, _, err := websocket.Dial(ctx, "ws://localhost/", &websocket.DialOptions{HTTPClient: &http.Client{Transport: tr}})
	check(t, err)
	t.Cleanup(func() { ws.CloseNow() })
	ws.SetReadLimit(-1)
	session, err := transport.Client(ctx, websocket.NetConn(ctx, ws, websocket.MessageBinary), id, reg.ID)
	check(t, err)
	client, err := remote.NewClient(ctx, session)
	check(t, err)
	t.Cleanup(func() { client.Close() })
	return client
}

func client(t *testing.T, ctx context.Context, id *identity.Identity, m *member) *remote.Client {
	t.Helper()
	socket, _, err := m.child.wait(ctx)
	check(t, err)
	return connect(t, ctx, id, m.Host, socket)
}

func TestMembers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	dir := filepath.Join(t.TempDir(), "state")
	c := open(t, ctx, dir)
	if another, err := Open(ctx, dir); err == nil {
		another.Close()
		t.Fatal("two connections in one state")
	}
	a, b := core(t), core(t)
	if _, err := c.start(ctx, a.Peer(), computer.Start{Ref: "same"}); !errors.Is(err, link.ErrDenied) {
		t.Fatal("unapproved Core", err)
	}
	check(t, c.Allow(ctx, a.Peer(), "first"))
	check(t, c.Allow(ctx, b.Peer(), "second"))
	members := []*member{start(t, ctx, c, a, "same"), start(t, ctx, c, a, "other"), start(t, ctx, c, b, "same")}
	ids := map[link.MachineID]bool{}
	for i, m := range members {
		if ids[m.Host.ID] {
			t.Fatal("duplicate Machine")
		}
		ids[m.Host.ID] = true
		id := a
		if i == 2 {
			id = b
		}
		_, pid, err := m.child.wait(ctx)
		check(t, err)
		if data, err := exec.Command("ps", "-o", "rss=", "-p", fmt.Sprint(pid)).Output(); err == nil {
			t.Logf("Host %d RSS (KiB): %s", i, data)
		}
		if data, err := os.ReadFile(fmt.Sprintf("/proc/%d/smaps_rollup", pid)); err == nil {
			for line := range strings.SplitSeq(string(data), "\n") {
				if strings.HasPrefix(line, "Pss:") {
					t.Logf("Host %d %s", i, line)
				}
			}
		}
		h := client(t, ctx, id, m)
		text := fmt.Sprintf("member-%d", i)
		result, err := h.Bash(ctx, "printf "+text, link.RunOptions{ID: "same", Wait: 5 * time.Second})
		check(t, err)
		if result.Result == nil || string(result.Result.Tail) != text {
			t.Fatal("command crossed Hosts")
		}
		shells, err := h.ListTerminals(ctx)
		check(t, err)
		if len(shells) != 0 {
			t.Fatal("terminal crossed Hosts")
		}
		term, err := h.OpenTerminal(ctx, link.TerminalOptions{Command: "exec cat"})
		check(t, err)
		defer term.Close()

	}
	check(t, c.Deny(ctx, a.Peer().ID))
	if members[0].child != nil || members[1].child != nil {
		t.Fatal("revoked Hosts still running")
	}
	shells, err := client(t, ctx, b, members[2]).ListTerminals(ctx)
	check(t, err)
	if len(shells) != 1 {
		t.Fatal("wrong Core stopped")
	}
	check(t, c.Close())
	c = open(t, ctx, dir)
	if _, err := c.start(ctx, a.Peer(), computer.Start{Ref: "same"}); !errors.Is(err, link.ErrDenied) {
		t.Fatal("revocation lost")
	}
	if start(t, ctx, c, b, "same").Host.ID != members[2].Host.ID {
		t.Fatal("Host replaced")
	}
	check(t, c.Quit(ctx))
}

func TestRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	// Keep the control socket path short on macOS.
	dir, err := os.MkdirTemp("/tmp", "conn-")
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	c := open(t, ctx, dir)
	id := core(t)
	check(t, c.Allow(ctx, id.Peer(), "core"))
	m := start(t, ctx, c, id, "a")
	h := client(t, ctx, id, m)
	opts := link.RunOptions{ID: "build", Cwd: dir, Timeout: time.Minute}
	const script = `printf x >> runs; mkfifo release; printf ready; read line < release; printf done`
	_, err = h.Bash(ctx, script, opts)
	check(t, err)
	output, err := h.OpenOutput(ctx, opts.ID, link.OutputOptions{Stream: link.Combined, Follow: true})
	check(t, err)
	buf := make([]byte, 5)
	_, err = io.ReadFull(output, buf)
	check(t, err)
	output.Close()
	if string(buf) != "ready" {
		t.Fatal("command not ready")
	}
	// Kill only the Host. The next start must be automatic, not a Start RPC.
	_, pid, err := m.child.wait(ctx)
	check(t, err)
	check(t, syscall.Kill(pid, syscall.SIGKILL))
	for {
		_, next, err := m.child.wait(ctx)
		check(t, err)
		if next != pid {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	h = client(t, ctx, id, m)
	running, err := h.Bash(ctx, script, opts)
	check(t, err)
	if running.State != link.Running {
		t.Fatal(running.State)
	}
	check(t, c.Close())
	// Simulate the launcher disappearing while the command is still
	// running. Wait for readiness before closing its end of stdin.
	cmd := exec.CommandContext(ctx, os.Args[0], "connection", "-state", dir, "-stop-with-parent")
	input, err := cmd.StdinPipe()
	check(t, err)
	check(t, cmd.Start())
	for Command(ctx, []string{"-state", dir, "status"}, io.Discard) != nil {
		select {
		case <-ctx.Done():
			t.Fatal("connection never became ready")
		case <-time.After(10 * time.Millisecond):
		}
	}
	check(t, input.Close())
	check(t, cmd.Wait())
	c = open(t, ctx, dir)
	restored := c.members[key(id.Peer().ID, "a")]
	if restored == nil || restored.child == nil || restored.Host.ID != m.Host.ID {
		t.Fatal("missing Host after update")
	}
	h = client(t, ctx, id, restored)
	_, err = h.Bash(ctx, "echo go > release", link.RunOptions{ID: "release", Cwd: dir, Timeout: time.Minute})
	check(t, err)
	done, err := h.WaitCommand(ctx, opts.ID, 5*time.Second)
	check(t, err)
	runs, err := os.ReadFile(filepath.Join(dir, "runs"))
	check(t, err)
	if string(runs) != "x" || done.Result == nil || string(done.Result.Tail) != "readydone" {
		t.Fatal("lost output or repeated command")
	}
}

func TestConnectionCrash(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	// Stop at the boundary between the two processes: only the connection dies.
	if dir := os.Getenv("TEST_CONNECTION_DIR"); dir != "" {
		c := open(t, ctx, dir)
		id, err := identity.Open(filepath.Join(dir, "test-core"))
		check(t, err)
		check(t, c.Allow(ctx, id.Peer(), "core"))
		m := start(t, ctx, c, id, "a")
		socket, _, err := m.child.wait(ctx)
		check(t, err)
		check(t, json.NewEncoder(os.Stdout).Encode(socket))
		<-ctx.Done()
		return
	}
	dir := filepath.Join(t.TempDir(), "state")
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestConnectionCrash$")
	cmd.Env = append(os.Environ(), "TEST_CONNECTION_DIR="+dir)
	ready, err := cmd.StdoutPipe()
	check(t, err)
	check(t, cmd.Start())
	var socket string
	check(t, json.NewDecoder(ready).Decode(&socket))
	check(t, cmd.Process.Kill())
	_ = cmd.Wait()
	// The orphan can still answer on the private socket. Open retires it.
	stopped := false
	defer func() {
		if !stopped {
			check(t, open(t, ctx, dir).Quit(ctx))
		}
	}()
	id, err := identity.Open(filepath.Join(dir, "test-core"))
	check(t, err)
	data, err := os.ReadFile(filepath.Join(dir, "hosts", key(id.Peer().ID, "a"), record))
	check(t, err)
	var m member
	check(t, json.Unmarshal(data, &m))
	connect(t, ctx, id, m.Host, socket)
	c := open(t, ctx, dir)
	stopped = true
	replacement := start(t, ctx, c, id, "a")
	if replacement.Host.ID != m.Host.ID {
		t.Fatal("wrong identity after crash")
	}
	if _, err := os.Stat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("old Host still serving")
	}
}

func TestQuit(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	dir := filepath.Join(t.TempDir(), "state")
	c := open(t, ctx, dir)
	id := core(t)
	check(t, c.Allow(ctx, id.Peer(), "core"))
	m := start(t, ctx, c, id, "a")
	h := client(t, ctx, id, m)
	// The background child detaches from the command's output and remains
	// after the shell has exited. Release it explicitly even on a test failure.
	path := filepath.Join(dir, "release")
	check(t, syscall.Mkfifo(path, 0600))
	pipe, err := os.OpenFile(path, os.O_RDWR, 0)
	check(t, err)
	defer pipe.Close()
	defer func() { _, _ = pipe.WriteString("go\n") }()
	detached, err := h.Bash(ctx, `nohup bash -c 'read x < release; echo done > result' </dev/null >/dev/null 2>&1 &`, link.RunOptions{ID: "detached", Cwd: dir, Wait: 5 * time.Second})
	check(t, err)
	if detached.State != link.Exited {
		t.Fatal("did not detach")
	}
	_, err = h.Bash(ctx, "exec sleep 60", link.RunOptions{ID: "busy"})
	check(t, err)
	check(t, c.Quit(ctx))
	d, err := daemon.OpenEmbedded(m.dir)
	check(t, err)
	defer d.Close()
	job, err := d.WaitCommand(ctx, "busy", 0)
	check(t, err)
	if job.State != link.Stopped {
		t.Fatal("command survived quit", job.State)
	}
	_, err = pipe.WriteString("go\n")
	check(t, err)
	for {
		data, err := os.ReadFile(filepath.Join(dir, "result"))
		if err == nil && string(data) == "done\n" {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("detached child did not survive")
		case <-time.After(10 * time.Millisecond):
		}
	}
}
