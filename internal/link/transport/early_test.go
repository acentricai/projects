//go:build darwin || linux

package transport

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	m "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/internal/peertls"
)

// tcpPair has kernel buffers, unlike net.Pipe, so writes don't wait for reads.
func tcpPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	check(t, err)
	defer ln.Close()
	left, err := net.Dial("tcp", ln.Addr().String())
	check(t, err)
	right, err := ln.Accept()
	check(t, err)
	t.Cleanup(func() { left.Close(); right.Close() })
	return left, right
}

func ends(t *testing.T, s *Session) {
	t.Helper()
	select {
	case <-s.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("session did not end")
	}
}

func TestEarlyClient(t *testing.T) {
	p := paired(t)
	left, right := tcpPair(t)
	servers := make(chan result, 1)
	go func() {
		s, err := Server(t.Context(), right, p.server, target)
		servers <- result{s, err}
	}()
	client, err := EarlyClient(t.Context(), left, p.client, target)
	check(t, err)
	defer client.Close()
	server := <-servers
	check(t, server.err)
	defer server.session.Close()
	exchange(t, client, server.session, []byte("from the client"))
	exchange(t, server.session, client, []byte("from the machine"))
	server.session.Close()
	ends(t, client)
	if client.Denied() {
		t.Fatal("a session that ended counts as refused")
	}
}

// The first request has to arrive before the machine has decided. That is what
// saves the round trip.
func TestEarlyClientDoesNotWait(t *testing.T) {
	for _, test := range []struct {
		name     string
		decision []byte
		denied   bool
	}{
		{"admitted", []byte{1}, false},
		{"refused", []byte{0}, true},
		{"nonsense", []byte{7}, true},
		{"lost", nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			p := paired(t)
			left, right := tcpPair(t)
			machine := make(chan error, 1)
			go func() {
				conn, err := peertls.Handshake(ctx, right, p.server, Protocol, true, func(identity.Peer) error { return nil })
				if err == nil {
					_, err = conn.Write([]byte{HostProtocol})
				}
				if err == nil {
					// Wait for the request, not just SYN: otherwise refusal can race Write.
					_, err = io.ReadFull(conn, make([]byte, 32+12+12+len("request")))
				}
				if err == nil {
					_, err = conn.Write(test.decision)
				}
				if test.name != "admitted" {
					right.Close()
				}
				machine <- err
			}()
			client, err := EarlyClient(ctx, left, p.client, target)
			check(t, err)
			defer client.Close()
			stream, err := client.OpenStream(ctx)
			check(t, err)
			_, err = stream.Write([]byte("request"))
			check(t, err)
			check(t, <-machine)
			if test.name == "admitted" {
				select {
				case <-client.Done():
					t.Fatal("session ended")
				case <-time.After(50 * time.Millisecond):
				}
			} else {
				ends(t, client)
			}
			if client.Denied() != test.denied {
				t.Fatalf("denied = %v", client.Denied())
			}
		})
	}
}

func TestEarlyClientRefused(t *testing.T) {
	p := paired(t)
	stranger := newIdentity(t)
	check(t, stranger.TrustMachine(t.Context(), target, p.server.Peer(), ""))
	for _, test := range []struct {
		name    string
		client  *identity.Identity
		machine m.MachineID
	}{{"stranger", stranger, target}, {"another machine", p.client, "other"}} {
		t.Run(test.name, func(t *testing.T) {
			// Each could lose the answer if the machine closed too soon.
			for range 50 {
				left, right := tcpPair(t)
				server := make(chan result, 1)
				go func() {
					s, err := Server(t.Context(), right, p.server, test.machine)
					server <- result{s, err}
				}()
				client, err := EarlyClient(t.Context(), left, test.client, target)
				check(t, err)
				if stream, err := client.OpenStream(t.Context()); err == nil {
					_, _ = stream.Write(make([]byte, 32<<10))
				}
				ends(t, client)
				if !client.Denied() {
					t.Fatal("the refusal got lost")
				}
				if r := <-server; r.session != nil || r.err == nil {
					t.Fatal("admitted")
				}
			}
		})
	}
}
