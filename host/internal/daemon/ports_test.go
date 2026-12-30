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
	"sync"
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
			check(t, d.SetPortPolicy(PortPolicy{Restrict: true}))
			if _, err := d.DialLoopback(ctx, port); !errors.Is(err, m.ErrDenied) {
				t.Fatalf("discovery granted access: %v", err)
			}
			check(t, d.SetPortPolicy(PortPolicy{Restrict: true, Allowed: []uint16{port}, Control: []uint16{port}}))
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
			policy := PortPolicy{Restrict: true, Allowed: []uint16{port}}
			check(t, d.SetPortPolicy(policy))
			policy.Allowed[0] = 0
			if err := d.SetPortPolicy(PortPolicy{Control: []uint16{0}}); !errors.Is(err, m.ErrInvalid) {
				t.Fatal(err)
			}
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
			check(t, d.SetPortPolicy(PortPolicy{Restrict: true}))
			if _, err := d.DialLoopback(t.Context(), port); !errors.Is(err, m.ErrDenied) {
				t.Fatal(err)
			}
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

// Without a policy every loopback port is reachable. A paired client can
// reach them from a command anyway.
func TestPortsOpenByDefault(t *testing.T) {
	d := testDaemon(t, t.TempDir())
	_, port := listenLocal(t, "127.0.0.1:0")
	_, other := listenLocal(t, "127.0.0.1:0")
	reach := func(port uint16) error {
		conn, err := d.DialLoopback(t.Context(), port)
		if err == nil {
			conn.Close()
		}
		return err
	}
	check(t, reach(port))
	// A list that would be ignored is a mistake, not an open policy.
	if err := d.SetPortPolicy(PortPolicy{Allowed: []uint16{port}}); !errors.Is(err, m.ErrInvalid) {
		t.Fatal("accepted allowed ports without Restrict", err)
	}
	check(t, d.SetPortPolicy(PortPolicy{Restrict: true, Allowed: []uint16{port}}))
	check(t, reach(port))
	if err := reach(other); !errors.Is(err, m.ErrDenied) {
		t.Fatal("reached a port outside the list", err)
	}
	// The daemon's own listeners stay out of reach under any policy.
	check(t, d.SetPortPolicy(PortPolicy{Control: []uint16{port}}))
	check(t, reach(other))
	if err := reach(port); !errors.Is(err, m.ErrDenied) {
		t.Fatal("reached a control port", err)
	}
}

func TestPortErrors(t *testing.T) {
	d := testDaemon(t, t.TempDir())
	ln, port := listenLocal(t, "127.0.0.1:0")
	check(t, d.SetPortPolicy(PortPolicy{Restrict: true, Allowed: []uint16{port}}))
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

func TestPortPolicyConcurrent(t *testing.T) {
	d := testDaemon(t, t.TempDir())
	_, port := listenLocal(t, "127.0.0.1:0")
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			if err := d.SetPortPolicy(PortPolicy{Restrict: true, Allowed: []uint16{port}, Control: []uint16{port}}); err != nil {
				t.Error(err)
			}
			if _, err := d.DialLoopback(t.Context(), port); !errors.Is(err, m.ErrDenied) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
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
	check(t, d.SetPortPolicy(PortPolicy{Restrict: true, Allowed: []uint16{5000}, Control: []uint16{5001}}))
	first()
	first()
	if !slices.Contains(d.ports.snapshot().Control, uint16(5000)) {
		t.Fatal("released another listener's reservation")
	}
	second()
	policy := d.ports.snapshot()
	if !slices.Equal(policy.Control, []uint16{5001}) || !slices.Equal(policy.Allowed, []uint16{5000}) {
		t.Fatal(policy)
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
