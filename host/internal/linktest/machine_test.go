//go:build darwin || linux

package linktest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/acentricai/projects/host/internal/daemon"
	m "github.com/acentricai/projects/internal/link"
)

func TestMachine(t *testing.T) {
	for _, name := range []string{"local", "remote"} {
		t.Run(name, func(t *testing.T) {
			d := host(t)
			var machine m.Machine = d
			if name == "remote" {
				machine = connect(t, d)
			}
			t.Run("commands", func(t *testing.T) { commands(t, machine) })
			t.Run("files", func(t *testing.T) { files(t, machine) })
			t.Run("terminal", func(t *testing.T) { terminalSession(t, machine) })
			t.Run("ports", func(t *testing.T) { ports(t, d, machine) })
		})
	}
}

func commands(t *testing.T, c m.Machine) {
	ctx := t.Context()
	dir := t.TempDir()
	opts := m.RunOptions{ID: "cmd", Cwd: dir, Env: map[string]string{"WORD": "value"}, Stdin: []byte{0, 1, 255}, Wait: 10 * time.Second}
	script := "printf %s \"$WORD\"; cat; printf error >&2; printf kept > \"$REMOTE_MACHINE_FILES_DIR/a b.txt\" && exit 7"
	cmd, err := c.Bash(ctx, script, opts)
	check(t, err)
	if cmd.State != m.Exited || *cmd.Result.ExitCode != 7 || len(cmd.Result.Files) != 1 || cmd.Result.Files[0].Size != 4 {
		t.Fatalf("files or exit failed: %+v", cmd.Result)
	}
	kept, err := c.OpenFile(ctx, cmd.Result.Files[0].Path, 0)
	check(t, err)
	if got := string(readAll(t, kept)); got != "kept" {
		t.Fatalf("command file %q", got)
	}
	opts.Wait = 0
	retry, err := c.Bash(ctx, script, opts)
	check(t, err)
	if !retry.StartedAt.Equal(cmd.StartedAt) {
		t.Fatal("duplicate command")
	}
	_, err = c.Bash(ctx, "true", opts)
	expect(t, err, m.ErrConflict)
	for stream, want := range map[m.OutputStream]string{m.Stdout: "alue\x00\x01\xff", m.Stderr: "rror"} {
		out, err := c.OpenOutput(ctx, cmd.ID, m.OutputOptions{Stream: stream, Offset: 1})
		check(t, err)
		if got := string(readAll(t, out)); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	literal := "$HOME * ' \xff"
	cmd, err = c.Exec(ctx, "/usr/bin/printf", []string{"%s", literal}, m.RunOptions{ID: "exec", Wait: 10 * time.Second})
	check(t, err)
	if cmd.State != m.Exited || *cmd.Result.ExitCode != 0 || string(cmd.Result.Tail) != literal {
		t.Fatalf("literal argument: %+v", cmd.Result)
	}
	_, err = c.WaitCommand(ctx, "missing", 0)
	expect(t, err, m.ErrNotFound)
	busy, err := c.Bash(ctx, "sleep 30", m.RunOptions{ID: "busy"})
	check(t, err)
	expect(t, c.ForgetCommand(ctx, busy.ID), m.ErrConflict)
	check(t, c.StopCommand(ctx, busy.ID))
	_, err = c.WaitCommand(ctx, busy.ID, 10*time.Second)
	check(t, err)
	for _, id := range []m.CommandID{"cmd", "exec", busy.ID} {
		check(t, c.ForgetCommand(ctx, id))
		_, err = c.WaitCommand(ctx, id, 0)
		expect(t, err, m.ErrNotFound)
	}
	expect(t, c.ForgetCommand(ctx, "cmd"), m.ErrNotFound)
}

func files(t *testing.T, c m.Machine) {
	ctx := t.Context()
	dir := t.TempDir() + "/child"
	check(t, c.Mkdir(ctx, dir))
	file := dir + "/content"
	src := strings.NewReader("untouched")
	expect(t, put(ctx, c, dir, src), m.ErrInvalid)
	if src.Len() != len("untouched") {
		t.Fatal("read source before opening destination")
	}
	expect(t, put(ctx, c, file, nil), m.ErrInvalid)
	data := bytes.Repeat([]byte{0, 255, 12, 7, 34}, 300001)
	check(t, put(ctx, c, file, bytes.NewReader(data)))
	check(t, os.Symlink("content", dir+"/link"))
	info, err := c.Stat(ctx, dir+"/link")
	check(t, err)
	if !info.IsSymlink() || info.LinkTarget != "content" {
		t.Fatal(info)
	}
	entries, err := c.ReadDir(ctx, dir)
	check(t, err)
	if len(entries) != 2 || entries[0].Name != "content" || entries[0].Size != int64(len(data)) || entries[0].ModTime.IsZero() {
		t.Fatal(entries)
	}
	r, err := c.OpenFile(ctx, dir+"/link", 777)
	check(t, err)
	if !bytes.Equal(readAll(t, r), data[777:]) {
		t.Fatal("file mismatch")
	}
	r, err = c.OpenFile(ctx, file, int64(len(data))+1)
	check(t, err)
	if len(readAll(t, r)) != 0 {
		t.Fatal("past EOF")
	}
	_, err = c.OpenFile(ctx, file, -1)
	expect(t, err, m.ErrInvalid)
	expect(t, c.Remove(ctx, dir), m.ErrConflict)
	check(t, c.Remove(ctx, dir+"/link"))
	check(t, c.Rename(ctx, file, dir+"/renamed"))
	_, err = c.Stat(ctx, file)
	expect(t, err, m.ErrNotFound)
	check(t, c.Remove(ctx, dir+"/renamed"))
	check(t, c.Remove(ctx, dir))
	// A write whose source fails creates nothing.
	broken := errors.New("source failed")
	expect(t, put(ctx, c, dir+".partial", io.MultiReader(strings.NewReader("some"), iotest.ErrReader(broken))), broken)
	_, err = c.Stat(ctx, dir+".partial")
	expect(t, err, m.ErrNotFound)

	// A conditional write replaces only what its caller last saw.
	edited := dir + ".edited"
	seen, err := c.WriteFile(ctx, edited, strings.NewReader("first"), m.WriteOptions{})
	check(t, err)
	if stat, err := c.Stat(ctx, edited); err != nil || stat != seen {
		t.Fatalf("write reported %+v, stat %+v %v", seen, stat, err)
	}
	next, err := c.WriteFile(ctx, edited, strings.NewReader("second!"), m.WriteOptions{Unchanged: &seen})
	check(t, err)
	_, err = c.WriteFile(ctx, edited, strings.NewReader("stale"), m.WriteOptions{Unchanged: &seen})
	expect(t, err, m.ErrConflict)
	if stat, err := c.Stat(ctx, edited); err != nil || stat != next {
		t.Fatalf("a refused write changed the file: %+v %v", stat, err)
	}
	check(t, c.Remove(ctx, edited))
}

func terminalSession(t *testing.T, c m.Machine) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	setup, stop := context.WithCancel(ctx)
	a, err := c.OpenTerminal(setup, m.TerminalOptions{Command: "stty -echo; printf ready; read x; printf '%s ' \"$x\"; stty size; exit 17"})
	stop()
	check(t, err)
	defer a.Close()
	readExact(t, a, "ready")
	id := a.Info().ID
	check(t, a.Close())
	list, err := c.ListTerminals(ctx)
	check(t, err)
	if len(list) != 1 || list[0].Attached || list[0].ID != id {
		t.Fatal(list)
	}
	b, err := c.AttachTerminal(ctx, id)
	check(t, err)
	defer b.Close()
	readExact(t, b, "ready")
	active, err := c.AttachTerminal(ctx, id)
	check(t, err)
	defer active.Close()
	_, err = b.Wait(ctx)
	expect(t, err, m.ErrDetached)
	_, err = b.Write([]byte("old\n"))
	expect(t, err, m.ErrDetached)
	size := m.TerminalSize{Cols: 120, Rows: 40}
	check(t, active.Resize(ctx, size))
	if active.Info().Size != size {
		t.Fatal(active.Info())
	}
	_, err = io.WriteString(active, "ok\n")
	check(t, err)
	code, err := active.Wait(ctx)
	check(t, err)
	if got := string(readAll(t, active)); code != 17 || got != "readyok 40 120\r\n" {
		t.Fatalf("exit %d, output %q", code, got)
	}
}

func ports(t *testing.T, d *daemon.Daemon, c m.Machine) {
	ctx := t.Context()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	check(t, err)
	defer ln.Close()
	port := uint16(ln.Addr().(*net.TCPAddr).Port)
	visible := func() bool {
		ports, err := c.ListPorts(ctx)
		check(t, err)
		for _, p := range ports {
			if p.Number == port && p.Address.IsLoopback() {
				return true
			}
		}
		return false
	}
	if !visible() {
		t.Fatal("missing service")
	}
	check(t, d.SetPortPolicy(daemon.PortPolicy{Restrict: true}))
	_, err = c.DialLoopback(ctx, port)
	expect(t, err, m.ErrDenied)
	allowed := []uint16{port}
	check(t, d.SetPortPolicy(daemon.PortPolicy{Restrict: true, Allowed: allowed}))
	finished := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(5 * time.Second))
			var b []byte
			b, err = io.ReadAll(conn)
			if err == nil {
				_, err = conn.Write(b)
			}
		}
		finished <- err
	}()
	setup, cancel := context.WithCancel(ctx)
	conn, err := c.DialLoopback(setup, port)
	cancel()
	check(t, err)
	defer conn.Close()
	check(t, conn.SetDeadline(time.Now().Add(5*time.Second)))
	data := bytes.Repeat([]byte{0, 1, 2, 255}, 200000)
	_, err = conn.Write(data)
	check(t, err)
	check(t, conn.(interface{ CloseWrite() error }).CloseWrite())
	if !bytes.Equal(readAll(t, conn), data) {
		t.Fatal("forwarding mismatch")
	}
	check(t, <-finished)
	check(t, d.SetPortPolicy(daemon.PortPolicy{Restrict: true, Allowed: allowed, Control: allowed}))
	if visible() {
		t.Fatal("visible control port")
	}
	_, err = c.DialLoopback(ctx, port)
	expect(t, err, m.ErrDenied)
}
