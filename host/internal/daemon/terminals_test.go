//go:build darwin || linux

package daemon

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	m "github.com/acentricai/projects/internal/link"
)

func terminalDaemon(t *testing.T) *Daemon {
	t.Helper()
	d := testDaemon(t, t.TempDir())
	t.Cleanup(func() { check(t, d.Close()) })
	return d
}

func openTerm(t *testing.T, d *Daemon, command string) m.Terminal {
	t.Helper()
	a, err := d.OpenTerminal(t.Context(), m.TerminalOptions{Command: command})
	check(t, err)
	return a
}

func readExact(t *testing.T, a m.Terminal, want string) {
	t.Helper()
	b := make([]byte, len(want))
	_, err := io.ReadFull(a, b)
	if err != nil || string(b) != want {
		t.Fatalf("read %q, %v, want %q", b, err, want)
	}
}

func TestTerminalInteractive(t *testing.T) {
	d := terminalDaemon(t)
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	check(t, os.Mkdir(home+"/work", 0700))
	a, err := d.OpenTerminal(ctx, m.TerminalOptions{
		Command: `test -t 0 && test -t 1 && test -t 2 || exit 2
stty -echo
printf '%s %s %s ' "$TERM" "$TOKEN" "${PWD##*/}"
stty size
read -r line
printf 'got %s ' "$line" >&2
stty size
exit 17`,
		Cwd: "~/work", Env: map[string]string{"TOKEN": "hello world"},
	})
	check(t, err)
	info := a.Info()
	if info.ID == "" || !info.Attached || info.StartedAt.IsZero() || info.Cwd != home+"/work" || info.Size != (m.TerminalSize{Cols: 80, Rows: 24}) {
		t.Fatalf("info: %+v", info)
	}
	readExact(t, a, "xterm-256color hello world work 24 80\r\n")
	size := m.TerminalSize{Cols: 120, Rows: 40}
	check(t, a.Resize(ctx, size))
	if a.Info().Size != size {
		t.Fatal(a.Info())
	}
	_, err = io.WriteString(a, "one two\n")
	check(t, err)
	code, err := a.Wait(ctx)
	check(t, err)
	if code != 17 || a.Info().Attached {
		t.Fatalf("code %d info %+v", code, a.Info())
	}
	got, err := io.ReadAll(a)
	check(t, err)
	if string(got) != "got one two 40 120\r\n" {
		t.Fatalf("output %q", got)
	}
	list, err := d.ListTerminals(ctx)
	check(t, err)
	if len(list) != 0 {
		t.Fatal(list)
	}
	if _, err := d.AttachTerminal(ctx, info.ID); !errors.Is(err, m.ErrNotFound) {
		t.Fatal(err)
	}
}

func TestTerminalReattach(t *testing.T) {
	d := terminalDaemon(t)
	ctx := t.Context()
	a := openTerm(t, d, `stty -echo; printf first; read a; printf ":%s" "$a"; read b; printf ":%s" "$b"`)
	id := a.Info().ID
	readExact(t, a, "first")
	wait := make(chan error, 1)
	go func() { _, err := a.Wait(ctx); wait <- err }()
	read := make(chan error, 1)
	go func() { _, err := a.Read(make([]byte, 1)); read <- err }()
	b, err := d.AttachTerminal(ctx, id)
	check(t, err)
	for _, err := range []error{<-wait, <-read, a.Resize(ctx, m.TerminalSize{Cols: 1, Rows: 1})} {
		if !errors.Is(err, m.ErrDetached) {
			t.Fatalf("expected detach, got %v", err)
		}
	}
	if _, err := a.Write([]byte("bad\n")); !errors.Is(err, m.ErrDetached) {
		t.Fatal(err)
	}
	check(t, a.Close())
	if a.Info().Attached || !b.Info().Attached {
		t.Fatal("wrong attachment")
	}
	readExact(t, b, "first")
	_, err = io.WriteString(b, "second\n")
	check(t, err)
	check(t, b.Close())
	check(t, b.Close())
	list, err := d.ListTerminals(ctx)
	check(t, err)
	if len(list) != 1 || list[0].Attached || list[0].ID != id {
		t.Fatalf("detached: %+v", list)
	}
	c, err := d.AttachTerminal(ctx, id)
	check(t, err)
	readExact(t, c, "first:second")
	_, err = io.WriteString(c, "third\n")
	check(t, err)
	readExact(t, c, ":third")
	code, err := c.Wait(ctx)
	check(t, err)
	if code != 0 {
		t.Fatal(code)
	}
	if _, err := b.Wait(ctx); !errors.Is(err, m.ErrDetached) {
		t.Fatal(err)
	}
}

func TestTerminalBlockedWrite(t *testing.T) {
	d := terminalDaemon(t)
	a := openTerm(t, d, "stty raw -echo; printf ready; exec sleep 30")
	readExact(t, a, "ready")
	written := make(chan error, 1)
	go func() { _, err := a.Write(make([]byte, 1<<20)); written <- err }()
	select {
	case err := <-written:
		t.Fatalf("unexpected write completion: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	check(t, a.Close())
	select {
	case err := <-written:
		if !errors.Is(err, m.ErrDetached) {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("write still blocked")
	}
	check(t, d.CloseTerminal(t.Context(), a.Info().ID))
}

func TestTerminalScrollback(t *testing.T) {
	d := terminalDaemon(t)
	a := openTerm(t, d, `stty -echo; printf prefix; head -c 524288 /dev/zero; printf end; read value; printf "%s" "$value"`)
	out := make([]byte, 6+524288+3)
	_, err := io.ReadFull(a, out)
	check(t, err)
	if !bytes.HasPrefix(out, []byte("prefix")) || !bytes.HasSuffix(out, []byte("end")) {
		t.Fatal("incorrect live bytes")
	}
	b, err := d.AttachTerminal(t.Context(), a.Info().ID)
	check(t, err)
	_, err = io.WriteString(b, "live\n")
	check(t, err)
	replay, err := io.ReadAll(b)
	check(t, err)
	if !bytes.Equal(replay, append(out[len(out)-scrollbackBytes:], "live"...)) {
		t.Fatalf("bad replay, got %d bytes", len(replay))
	}
}

func TestTerminalClose(t *testing.T) {
	d := terminalDaemon(t)
	a := openTerm(t, d, "trap '' HUP; printf ready; exec sleep 30")
	readExact(t, a, "ready")
	b := openTerm(t, d, "exec sleep 30")
	check(t, b.Close())
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if err := d.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	code, err := a.Wait(t.Context())
	check(t, err)
	if code != 137 {
		t.Fatalf("stubborn child exit %d", code)
	}
	if _, err := d.OpenTerminal(t.Context(), m.TerminalOptions{}); !errors.Is(err, m.ErrOffline) {
		t.Fatal(err)
	}
	list, err := d.ListTerminals(t.Context())
	check(t, err)
	if len(list) != 0 {
		t.Fatal(list)
	}
}

func TestTerminalLoginShell(t *testing.T) {
	d := terminalDaemon(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SHELL", home+"/shell")
	check(t, os.WriteFile(home+"/shell", []byte("#!/bin/sh\nprintf '%s %s ' \"$1\" \"$TERM\"\nstty size\n"), 0700))
	a, err := d.OpenTerminal(t.Context(), m.TerminalOptions{
		Env:  map[string]string{"TERM": "vt100"},
		Size: m.TerminalSize{Cols: 100, Rows: 45},
	})
	check(t, err)
	if a.Info().Cwd != home {
		t.Fatal(a.Info())
	}
	b, err := io.ReadAll(a)
	check(t, err)
	if string(b) != "-l vt100 45 100\r\n" {
		t.Fatalf("login shell: %q", b)
	}
}

func TestTerminalValidationAndCancellation(t *testing.T) {
	d := terminalDaemon(t)
	ctx := t.Context()
	for _, opts := range []m.TerminalOptions{
		{Size: m.TerminalSize{Cols: 80}}, {Command: "bad\x00"}, {Cwd: "relative"}, {Env: map[string]string{"=": "x"}},
	} {
		if _, err := d.OpenTerminal(ctx, opts); !errors.Is(err, m.ErrInvalid) {
			t.Fatal(err)
		}
	}
	if _, err := d.OpenTerminal(ctx, m.TerminalOptions{Cwd: t.TempDir() + "/missing"}); !errors.Is(err, m.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := d.AttachTerminal(ctx, " "); !errors.Is(err, m.ErrInvalid) {
		t.Fatal(err)
	}
	if err := d.CloseTerminal(ctx, "unknown"); !errors.Is(err, m.ErrNotFound) {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	a := openTerm(t, d, "printf ready; exec sleep 30")
	readExact(t, a, "ready")
	id := a.Info().ID
	_, openErr := d.OpenTerminal(canceled, m.TerminalOptions{})
	_, attachErr := d.AttachTerminal(canceled, id)
	_, listErr := d.ListTerminals(canceled)
	_, waitErr := a.Wait(canceled)
	for _, err := range []error{openErr, attachErr, listErr, waitErr, d.CloseTerminal(canceled, id), a.Resize(canceled, m.TerminalSize{Cols: 1, Rows: 1})} {
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	if err := a.Resize(ctx, m.TerminalSize{}); !errors.Is(err, m.ErrInvalid) {
		t.Fatal(err)
	}
	other := testDaemon(t, filepath.Dir(d.root))
	if _, err := other.AttachTerminal(ctx, id); !errors.Is(err, m.ErrNotFound) {
		t.Fatal(err)
	}
	if !a.Info().Attached {
		t.Fatal("canceled operation detached session")
	}
	check(t, d.CloseTerminal(ctx, id))
	code, err := a.Wait(ctx)
	check(t, err)
	if code != 129 {
		t.Fatalf("SIGHUP exit %d", code)
	}
}

func TestTerminalSlowReader(t *testing.T) {
	d := terminalDaemon(t)
	a := openTerm(t, d, `stty -echo; head -c 5000000 /dev/zero; printf ready; read line; printf "%s" "$line"`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := a.Wait(ctx); !errors.Is(err, m.ErrDetached) {
		t.Fatalf("slow reader: %v", err)
	}
	b, err := d.AttachTerminal(ctx, a.Info().ID)
	check(t, err)
	_, err = io.WriteString(b, "back\n")
	check(t, err)
	data, err := io.ReadAll(b)
	check(t, err)
	if !bytes.HasSuffix(data, []byte("readyback")) {
		t.Fatalf("unexpected output after reattach (%d bytes)", len(data))
	}
}

func TestTerminalConcurrentAttachments(t *testing.T) {
	d := terminalDaemon(t)
	a := openTerm(t, d, "exec sleep 30")
	id := a.Info().ID
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			b, err := d.AttachTerminal(t.Context(), id)
			if err != nil {
				t.Error(err)
				return
			}
			_, err = b.Write([]byte{'x'})
			if err != nil && !errors.Is(err, m.ErrDetached) {
				t.Error(err)
			}
			if _, err := d.ListTerminals(t.Context()); err != nil {
				t.Error(err)
			}
			if err := b.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	check(t, d.CloseTerminal(t.Context(), id))
}

// The session exits with the shell even if a child holds the slave open.
func TestTerminalDrainAfterExit(t *testing.T) {
	d := terminalDaemon(t)
	a := openTerm(t, d, `trap '' HUP; sleep 3 & printf final; exit 7`)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	code, err := a.Wait(ctx)
	check(t, err)
	if code != 7 {
		t.Fatalf("exit %d", code)
	}
	data, err := io.ReadAll(a)
	check(t, err)
	if string(data) != "final" {
		t.Fatalf("final output %q", data)
	}
}

func TestScrollbackWrap(t *testing.T) {
	var scroll scrollBuffer
	var history []byte
	for _, n := range []int{0, 17, scrollbackBytes - 18, 3, scrollbackBytes, 2*scrollbackBytes + 7, 0, 113} {
		p := make([]byte, n)
		for i := range p {
			p[i] = byte((len(history) + i) % 251)
		}
		scroll.write(p)
		history = append(history, p...)
		var replay bytes.Buffer
		scroll.writeTo(&replay)
		if !bytes.Equal(replay.Bytes(), history[max(0, len(history)-scrollbackBytes):]) {
			t.Fatalf("incorrect replay after %d bytes", len(history))
		}
	}
}
