//go:build darwin || linux

package transport

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	m "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/internal/peertls"
)

const target m.MachineID = "home"

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newIdentity(t *testing.T) *identity.Identity {
	t.Helper()
	id, err := identity.Open(t.TempDir())
	check(t, err)
	return id
}

type peers struct{ client, server *identity.Identity }

func paired(t *testing.T) peers {
	t.Helper()
	p := peers{newIdentity(t), newIdentity(t)}
	check(t, p.client.TrustMachine(t.Context(), target, p.server.Peer(), "home"))
	check(t, p.server.TrustClient(t.Context(), p.client.Peer(), "core"))
	return p
}

type result struct {
	session *Session
	err     error
}

func handshake(t *testing.T, p peers, left, right net.Conn, serverID m.MachineID, a, b settings) (result, result) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	ch := make(chan result, 1)
	go func() {
		s, err := establish(ctx, right, p.server, serverID, true, b)
		ch <- result{s, err}
	}()
	c, err := establish(ctx, left, p.client, target, false, a)
	server := <-ch
	for _, s := range []*Session{c, server.session} {
		if s != nil {
			t.Cleanup(func() { s.Close() })
		}
	}
	return result{c, err}, server
}

func pair(t *testing.T, p peers) (*Session, *Session) {
	t.Helper()
	a, b := net.Pipe()
	left, right := handshake(t, p, a, b, target, defaults(), defaults())
	check(t, left.err)
	check(t, right.err)
	return left.session, right.session
}

func TestHandshake(t *testing.T) {
	p := paired(t)
	client, server := pair(t, p)
	if client.Peer().ID != p.server.Peer().ID || server.Peer().ID != p.client.Peer().ID {
		t.Fatal("wrong authenticated identity")
	}
	for _, s := range []*Session{client, server} {
		if s.Protocol() != Protocol || s.MachineID() != target {
			t.Fatal("wrong protocol or machine")
		}
		s.Peer().PublicKey[0] ^= 1
		check(t, s.Peer().Validate())
		check(t, s.Recheck(t.Context()))
	}
}

func TestRejectHandshake(t *testing.T) {
	p := paired(t)
	impostor := newIdentity(t)
	for _, test := range []struct {
		name       string
		parties    peers
		machine    m.MachineID
		version    string
		wantDenied bool
	}{
		{"wrong client", peers{impostor, p.server}, target, Protocol, true},
		{"wrong server", peers{p.client, impostor}, target, Protocol, true},
		{"different logical machine", p, "other", Protocol, true},
		{"no common version", p, target, "other", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			check(t, impostor.TrustMachine(t.Context(), target, p.server.Peer(), "home"))
			a, b := net.Pipe()
			cfg := defaults()
			cfg.protocol = test.version
			left, right := handshake(t, test.parties, a, b, test.machine, defaults(), cfg)
			if left.err == nil || right.err == nil || left.session != nil || right.session != nil {
				t.Fatalf("session admitted: %v %v", left.err, right.err)
			}
			if test.wantDenied && !errors.Is(left.err, m.ErrDenied) {
				t.Fatalf("client: %v server: %v", left.err, right.err)
			}
			if errors.Is(left.err, context.DeadlineExceeded) || errors.Is(right.err, context.DeadlineExceeded) {
				t.Fatalf("rejection hung: %v %v", left.err, right.err)
			}
		})
	}
}

func TestAdmissionCancellation(t *testing.T) {
	p := paired(t)
	for _, beforeTLS := range []bool{true, false} {
		a, b := net.Pipe()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { _, err := Client(ctx, a, p.client, target); done <- err }()
		check(t, b.SetDeadline(time.Now().Add(3*time.Second)))
		if beforeTLS {
			_, err := b.Read(make([]byte, 1))
			check(t, err)
		} else {
			cert, err := peertls.Certificate(p.server)
			check(t, err)
			tlsServer := tls.Server(b, &tls.Config{
				Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequireAnyClientCert,
				NextProtos: []string{Protocol}, MinVersion: tls.VersionTLS13, SessionTicketsDisabled: true,
			})
			// Complete TLS and consume the admission request but never reply.
			_, err = tlsServer.Write([]byte{HostProtocol})
			check(t, err)
			_, err = io.ReadFull(tlsServer, make([]byte, 32))
			check(t, err)
		}
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("cancellation failed to interrupt setup")
		}
		b.Close()
	}
}

func TestInvalidSetup(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	if _, err := Server(t.Context(), a, nil, target); !errors.Is(err, m.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := b.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatal("failed setup left connection open")
	}
	if _, err := Client(t.Context(), nil, nil, ""); !errors.Is(err, m.ErrInvalid) {
		t.Fatal(err)
	}
}

// A server with the pinned key still has to negotiate our application protocol.
func TestMissingALPN(t *testing.T) {
	p := paired(t)
	a, b := net.Pipe()
	defer b.Close()
	cert, err := peertls.Certificate(p.server)
	check(t, err)
	server := tls.Server(b, &tls.Config{Certificates: []tls.Certificate{cert}, SessionTicketsDisabled: true})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.HandshakeContext(ctx) }()
	_, err = Client(ctx, a, p.client, target)
	if !errors.Is(err, m.ErrInvalid) {
		t.Fatalf("no ALPN: %v", err)
	}
	if err := <-done; err == nil {
		t.Fatal("unversioned server finished handshake")
	}
}

func TestNoClientCertificate(t *testing.T) {
	p := paired(t)
	a, b := net.Pipe()
	defer a.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := Server(ctx, b, p.server, target); done <- err }()
	// Authenticate the test server but withhold the client certificate.
	client := tls.Client(a, &tls.Config{
		MinVersion: tls.VersionTLS13, NextProtos: []string{Protocol},
		InsecureSkipVerify: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			return p.client.VerifyMachine(ctx, target, state.PeerCertificates[0].PublicKey.(ed25519.PublicKey))
		},
	})
	err := client.HandshakeContext(ctx)
	if err == nil {
		_, err = client.Read(make([]byte, 1))
	}
	if err == nil {
		t.Fatal("unidentified client accepted")
	}
	if err := <-done; err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected client authentication failure: %v", err)
	}
}

func TestUnsupportedHostProtocol(t *testing.T) {
	p := paired(t)
	for _, protocol := range []string{Protocol, ReverseProtocol} {
		t.Run(protocol, func(t *testing.T) {
			left, right := net.Pipe()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				defer right.Close()
				conn, err := peertls.Handshake(ctx, right, p.server, protocol, true, func(identity.Peer) error { return nil })
				if err == nil {
					_, err = conn.Write([]byte{0})
				}
				done <- err
			}()
			var err error
			if protocol == Protocol {
				_, err = EarlyClient(ctx, left, p.client, target)
			} else {
				_, err = ReverseClient(ctx, left, p.client)
			}
			check(t, <-done)
			var outdated *UnsupportedProtocol
			if !errors.As(err, &outdated) || outdated.Version != 0 || outdated.Host != p.server.Peer().MachineID() {
				t.Fatalf("got %v", err)
			}
		})
	}
}
