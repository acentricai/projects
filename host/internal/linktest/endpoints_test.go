//go:build darwin || linux

package linktest

import (
	"errors"
	"io"
	"net"
	"testing"
	"time"

	m "github.com/acentricai/projects/internal/link"
)

func echoConn(c net.Conn) {
	defer c.Close()
	io.Copy(c, c)
}

// roundTrip plays a process on the machine that connects to the socket.
func roundTrip(t *testing.T, path string) {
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

func socketGone(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for {
		c, err := net.DialTimeout("unix", path, time.Second)
		if err != nil {
			return
		}
		c.Close()
		if time.Now().After(deadline) {
			t.Fatal("socket still accepts connections")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestEndpointStreams(t *testing.T) {
	c := connect(t, host(t))
	ctx := t.Context()
	_, err := c.Listen(ctx, "not/valid")
	expect(t, err, m.ErrInvalid)

	ln, err := c.Listen(ctx, "tools")
	check(t, err)
	path := ln.Addr().String()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go echoConn(conn)
		}
	}()
	roundTrip(t, path)
	roundTrip(t, path)

	// Closing the listener removes the socket and ends a pending accept.
	check(t, ln.Close())
	socketGone(t, path)
	if _, err := ln.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("accept after close: %v", err)
	}
	// Listening again under a name replaces the earlier listener, which can
	// no longer take connections meant for its successor.
	quiet, err := c.Listen(ctx, "quiet")
	check(t, err)
	again, err := c.Listen(ctx, "quiet")
	check(t, err)
	if _, err := quiet.Accept(); err == nil {
		t.Fatal("replaced listener still accepts")
	}
	go func() {
		if conn, err := again.Accept(); err == nil {
			echoConn(conn)
		}
	}()
	roundTrip(t, again.Addr().String())

	// Losing the session removes the socket as well.
	last := again.Addr().String()
	check(t, c.Close())
	socketGone(t, last)
	if _, err := again.Accept(); err == nil {
		t.Fatal("accept succeeded without a session")
	}
}
