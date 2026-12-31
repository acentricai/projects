package hosts

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/linktest"
	"github.com/acentricai/projects/internal/link/remote"
	"github.com/acentricai/projects/internal/link/transport"
	"github.com/coder/websocket"
)

type testHost struct {
	linktest.Machine
	key     *identity.Identity
	network chan struct{}
}

func (h *testHost) Identity() *identity.Identity { return h.key }
func (h *testHost) Info() link.Info {
	info := h.Machine.Info()
	info.ID = h.key.Peer().MachineID()
	return info
}
func (h *testHost) Listen(ctx context.Context, name string) (net.Listener, error) {
	if name == "network" {
		select {
		case <-h.network:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return net.Listen("tcp", "127.0.0.1:0")
}

func TestReverseWebSocket(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	key, err := identity.Open(t.TempDir())
	check(t, err)
	host := id.Host(key.Peer().MachineID())
	tools, network := make(chan id.Host, 2), make(chan id.Host, 2)
	serve := func(ready chan<- id.Host) func(context.Context, id.Host, net.Listener) error {
		return func(ctx context.Context, session id.Host, ln net.Listener) error {
			ready <- session
			_, err := ln.Accept()
			return err
		}
	}
	s := service(t, storetest.Dir(t), Endpoints{Tools: serve(tools), Network: serve(network)})
	check(t, key.TrustClient(ctx, s.key.Peer(), "core"))
	register(t, s, key.Peer().PublicKey, "")
	server := httptest.NewServer(http.HandlerFunc(s.ReverseWebSocket))
	defer server.Close()
	url := "ws" + strings.TrimPrefix(server.URL, "http")
	header := http.Header{"X-Machine-Id": {string(host)}}
	for _, hdr := range []http.Header{nil, {"X-Machine-Id": {"unknown"}}, {"X-Machine-Id": {string(host)}, "Origin": {"", "https://browser.example"}}} {
		ws, res, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: hdr})
		if ws != nil {
			ws.CloseNow()
		}
		if err == nil || res == nil || res.StatusCode != 403 {
			t.Fatalf("invalid headers accepted: %v", err)
		}
	}
	connect := func(key *identity.Identity) (*transport.Session, error) {
		t.Helper()
		ws, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: header})
		check(t, err)
		return transport.ReverseServer(ctx, websocket.NetConn(ctx, ws, websocket.MessageBinary), key, link.MachineID(host), s.key.Peer().ID)
	}
	// Even a second registered Host may not borrow another's header.
	other, err := identity.Open(t.TempDir())
	check(t, err)
	register(t, s, other.Peer().PublicKey, "")
	check(t, other.TrustClient(ctx, s.key.Peer(), "core"))
	if session, err := connect(other); err == nil {
		session.Close()
		t.Fatal("wrong key accepted")
	}

	await := func(ch <-chan id.Host) {
		t.Helper()
		select {
		case got := <-ch:
			if got != host {
				t.Fatal("wrong session identity")
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	var previous int64
	for range 2 {
		h := &testHost{key: key, network: make(chan struct{})}
		session, err := connect(key)
		check(t, err)
		done := make(chan error, 1)
		go func() { done <- remote.Serve(ctx, session, h) }()
		await(tools)
		if _, ok := s.Ready(host); ok {
			t.Fatal("ready before both endpoints")
		}
		close(h.network)
		await(network)
		gen, ok := s.Ready(host)
		if !ok || gen <= previous {
			t.Fatal("not ready on the new generation")
		}
		previous = gen
		if gen == 1 {
			session.Close()
		} else {
			check(t, s.Revoke(ctx, host))
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case err := <-done:
			check(t, err)
		}
		for {
			if _, ok := s.Ready(host); !ok {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("stale ready")
			case <-time.After(time.Millisecond):
			}
		}
	}
}

func TestProviderRedirect(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Redirect(w, r, "/private", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	p := dialPace{turn: make(chan struct{}, 1)}
	d := p.forHost("test")
	_, err := d.connect(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"))
	if !errors.Is(err, link.ErrOffline) || calls.Load() != 1 {
		t.Fatal("provider URL leaked or redirect followed")
	}
}

// A protocol warning must be attributable to an authenticated key. Recreate
// the small, stable TLS preamble of an old Host, without opening any streams.
func TestOutdatedHostStatus(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	key, err := identity.Open(t.TempDir())
	check(t, err)
	s := service(t, storetest.Dir(t), Endpoints{Tools: idle})
	host := register(t, s, key.Peer().PublicKey, "")
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	check(t, err)
	a, b := net.Pipe()
	defer b.Close()
	m := s.binding(host).machine
	done := make(chan error, 1)
	go func() { done <- m.Accept(a) }()
	conn := tls.Server(b, &tls.Config{MinVersion: tls.VersionTLS13, SessionTicketsDisabled: true, ClientAuth: tls.RequireAnyClientCert, Certificates: []tls.Certificate{{Certificate: [][]byte{cert}, PrivateKey: key}}, NextProtos: []string{transport.ReverseProtocol}})
	check(t, conn.HandshakeContext(ctx))
	_, err = conn.Write([]byte{0})
	check(t, err)
	if err := <-done; err == nil {
		t.Fatal("incompatible Host accepted")
	}
	status, err := s.Status(host)
	check(t, err)
	if status.Online || status.Ready || status.Problem != Outdated {
		t.Fatal(status)
	}
}
