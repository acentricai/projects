//go:build darwin || linux

package daemon

import (
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	m "github.com/acentricai/projects/internal/link"
)

func echoOnce(ln net.Listener) {
	c, err := ln.Accept()
	if err != nil {
		return
	}
	defer c.Close()
	io.Copy(c, c)
}

func endpointEcho(t *testing.T, path string) {
	t.Helper()
	c, err := net.DialTimeout("unix", path, time.Second)
	check(t, err)
	defer c.Close()
	check(t, c.SetDeadline(time.Now().Add(4*time.Second)))
	_, err = c.Write([]byte("ping"))
	check(t, err)
	check(t, c.(*net.UnixConn).CloseWrite())
	got, err := io.ReadAll(c)
	if err != nil || string(got) != "ping" {
		t.Fatalf("echo %q, %v", got, err)
	}
}

func TestEndpointListen(t *testing.T) {
	d := terminalDaemon(t)
	ctx := t.Context()
	for _, name := range []string{"", "a/b", ".hidden", "-flag", "two words", strings.Repeat("a", 49)} {
		if _, err := d.Listen(ctx, name); !errors.Is(err, m.ErrInvalid) {
			t.Fatalf("name %q: %v", name, err)
		}
	}
	first, err := d.Listen(ctx, "tools")
	check(t, err)
	path := first.Addr().String()
	go echoOnce(first)
	endpointEcho(t, path)

	// The newest listener takes the name. Closing the old one afterwards
	// must leave the new socket in place.
	second, err := d.Listen(ctx, "tools")
	check(t, err)
	if second.Addr().String() != path {
		t.Fatalf("path changed from %s to %s", path, second.Addr())
	}
	if _, err := first.Accept(); err == nil {
		t.Fatal("replaced listener still accepts")
	}
	first.Close()
	go echoOnce(second)
	endpointEcho(t, path)

	check(t, second.Close())
	if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
		c.Close()
		t.Fatal("socket left behind after close")
	}
	third, err := d.Listen(ctx, "tools")
	check(t, err)
	check(t, d.Close())
	if _, err := third.Accept(); err == nil {
		t.Fatal("listener survived daemon shutdown")
	}
	if _, err := d.Listen(ctx, "tools"); !errors.Is(err, m.ErrOffline) {
		t.Fatalf("listen after shutdown: %v", err)
	}
}

// A client that closes its listener and listens again does not wait for the
// host to finish closing. The new listener must never find the old socket
// still bound, and the old one must not take the new socket with it.
func TestEndpointListenDuringClose(t *testing.T) {
	d := terminalDaemon(t)
	ctx := t.Context()
	for attempt := range 2000 {
		old, err := d.Listen(ctx, "tools")
		check(t, err)
		closed := make(chan struct{})
		go func() {
			old.Close()
			close(closed)
		}()
		next, err := d.Listen(ctx, "tools")
		if err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
		<-closed
		if _, err := os.Stat(next.Addr().String()); err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
		check(t, next.Close())
	}
}
