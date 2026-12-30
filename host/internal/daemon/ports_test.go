//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	m "github.com/acentricai/projects/internal/link"
)

func listenLocal(t *testing.T, addr string) (*net.TCPListener, uint16) {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil && addr == "[::1]:0" {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	check(t, err)
	t.Cleanup(func() { ln.Close() })
	l := ln.(*net.TCPListener)
	return l, l.Addr().(*net.TCPAddr).AddrPort().Port()
}

func TestPortDiscovery(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:0", "[::1]:0"} {
		t.Run(addr, func(t *testing.T) {
			d := testDaemon(t, t.TempDir())
			ctx := t.Context()
			ln, port := listenLocal(t, addr)
			expected := ln.Addr().(*net.TCPAddr).AddrPort().Addr()
			list, err := d.ListPorts(ctx)
			check(t, err)
			i := slices.IndexFunc(list, func(p m.Port) bool { return p.Number == port && p.Address == expected })
			if i < 0 {
				t.Fatalf("missing listener %s", ln.Addr())
			}
			if list[i].PID != os.Getpid() || list[i].Process == "" {
				t.Fatalf("missing owner: %+v", list[i])
			}
			_, err = d.ReserveControlPort(port)
			check(t, err)
			list, err = d.ListPorts(ctx)
			check(t, err)
			if slices.ContainsFunc(list, func(p m.Port) bool { return p.Number == port }) {
				t.Fatal("control port visible")
			}
			if _, err := d.DialLoopback(ctx, port); !errors.Is(err, m.ErrDenied) {
				t.Fatalf("control port accessible: %v", err)
			}
			check(t, ln.SetDeadline(time.Now().Add(30*time.Millisecond)))
			if conn, err := ln.Accept(); err == nil {
				conn.Close()
				t.Fatal("unexpected probe or unauthorized dial")
			} else if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatal(err)
			}
		})
	}
}

func TestPortListOrder(t *testing.T) {
	v6 := netip.IPv6Loopback()
	in := []m.Port{
		{Number: 90, Address: v6},
		{Number: 90, Address: loopback4},
		{Number: 0, Address: loopback4},
		{Number: 90, Address: netip.MustParseAddr("::ffff:127.0.0.1"), PID: 12},
		{Number: 10, Address: netip.MustParseAddr("192.0.2.1")},
		{Number: 80, Address: netip.IPv6Unspecified()},
		{Number: 80, Address: netip.IPv4Unspecified()},
		{Number: 100, Address: loopback4},
	}
	want := []m.Port{in[6], in[5], {Number: 90, Address: loopback4, PID: 12}, in[0]}
	if got := visiblePorts(in, []uint16{100}); !slices.Equal(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestPortStreams(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:0", "[::1]:0"} {
		t.Run(addr, func(t *testing.T) {
			d := testDaemon(t, t.TempDir())
			ln, port := listenLocal(t, addr)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			conn, err := d.DialLoopback(ctx, port)
			check(t, err)
			defer conn.Close()
			cancel()
			if conn.RemoteAddr().String() != ln.Addr().String() {
				t.Fatalf("unexpected peer: %v", conn.RemoteAddr())
			}
			deadline := time.Now().Add(3 * time.Second)
			check(t, ln.SetDeadline(deadline))
			peer, err := ln.Accept()
			check(t, err)
			defer peer.Close()
			check(t, conn.SetDeadline(deadline))
			check(t, peer.SetDeadline(deadline))
			const msg = "\x00\xffhello"
			for _, pair := range [][2]net.Conn{{conn, peer}, {peer, conn}} {
				_, err := io.WriteString(pair[0], msg)
				check(t, err)
				buf := make([]byte, len(msg))
				_, err = io.ReadFull(pair[1], buf)
				check(t, err)
				if string(buf) != msg {
					t.Fatalf("got %q", buf)
				}
			}
		})
	}
}

func TestPortErrors(t *testing.T) {
	d := testDaemon(t, t.TempDir())
	ln, port := listenLocal(t, "127.0.0.1:0")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := d.ListPorts(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := d.DialLoopback(ctx, port); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := d.DialLoopback(t.Context(), 0); !errors.Is(err, m.ErrInvalid) {
		t.Fatal(err)
	}
	check(t, ln.Close())
	if c, err := d.DialLoopback(t.Context(), port); !errors.Is(err, m.ErrNotFound) {
		if c != nil {
			c.Close()
		}
		t.Fatalf("closed listener: %v", err)
	}
}

func TestControlReservations(t *testing.T) {
	d := testDaemon(t, t.TempDir())
	defer d.Close()
	if _, err := d.ReserveControlPort(0); !errors.Is(err, m.ErrInvalid) {
		t.Fatal(err)
	}
	first, err := d.ReserveControlPort(5000)
	check(t, err)
	second, err := d.ReserveControlPort(5000)
	check(t, err)
	first()
	first()
	if !slices.Contains(d.ports.control(), uint16(5000)) {
		t.Fatal("released another listener's reservation")
	}
	second()
	if left := d.ports.control(); len(left) != 0 {
		t.Fatal(left)
	}
}

func TestPortOwners(t *testing.T) {
	dir := t.TempDir()
	d := testDaemon(t, dir)
	defer d.Close()
	ctx := t.Context()
	exe, err := os.Executable()
	check(t, err)
	owner := func(file string) m.Port {
		t.Helper()
		var found m.Port
		waitFor(t, func() bool {
			data, err := os.ReadFile(file)
			if err != nil {
				return false
			}
			port, err := strconv.Atoi(string(data))
			check(t, err)
			list, err := d.ListPorts(ctx)
			check(t, err)
			for _, p := range list {
				if p.Number == uint16(port) && p.PID != 0 {
					found = p
					return true
				}
			}
			return false
		})
		return found
	}
	_, err = d.Exec(ctx, exe, []string{"__listen", dir + "/command"}, m.RunOptions{ID: "server"})
	check(t, err)
	defer func() {
		check(t, d.StopCommand(ctx, "server"))
		ended(t, d, "server")
	}()
	if p := owner(dir + "/command"); p.Command != "server" || p.Terminal != "" {
		t.Fatalf("command not named: %+v", p)
	}
	term, err := d.OpenTerminal(ctx, m.TerminalOptions{Command: "'" + exe + "' __listen '" + dir + "/terminal'"})
	check(t, err)
	defer d.CloseTerminal(ctx, term.Info().ID)
	if p := owner(dir + "/terminal"); p.Terminal != term.Info().ID || p.Command != "" {
		t.Fatalf("terminal not named: %+v", p)
	}
}
