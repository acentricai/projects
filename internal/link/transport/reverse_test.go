//go:build darwin || linux

package transport

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	m "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
)

func reversePair(t *testing.T, p peers, machine m.MachineID, expected identity.PeerID) (result, result) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	left, right := net.Pipe()
	done := make(chan result, 1)
	go func() {
		s, err := ReverseServer(ctx, right, p.server, machine, expected)
		done <- result{s, err}
	}()
	c, err := ReverseClient(ctx, left, p.client)
	server := <-done
	for _, s := range []*Session{c, server.session} {
		if s != nil {
			t.Cleanup(func() { s.Close() })
		}
	}
	return result{c, err}, server
}

func TestReverseAdmission(t *testing.T) {
	ctx := t.Context()
	p := paired(t)
	other := newIdentity(t)
	check(t, p.server.TrustClient(ctx, other.Peer(), "also allowed"))
	// Different logical machines may use one application-managed key.
	const second m.MachineID = "work"
	check(t, p.client.TrustMachine(ctx, second, p.server.Peer(), "work"))
	client, server := reversePair(t, p, second, p.client.Peer().ID)
	check(t, client.err)
	check(t, server.err)
	if client.session.IsServer() || !server.session.IsServer() {
		t.Fatal("reversed application roles")
	}
	for _, s := range []*Session{client.session, server.session} {
		if s.MachineID() != second || s.Protocol() != ReverseProtocol {
			t.Fatal("incorrect reverse binding")
		}
		check(t, s.Recheck(ctx))
	}
	check(t, p.client.RevokeMachine(ctx, second))
	if err := client.session.Recheck(ctx); !errors.Is(err, m.ErrDenied) {
		t.Fatal("revoked pin accepted", err)
	}

	for _, tc := range []struct {
		name     string
		machine  m.MachineID
		expected identity.PeerID
	}{
		{"other authorized client", target, other.Peer().ID},
		{"unpinned machine on a known key", second, p.client.Peer().ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := reversePair(t, p, tc.machine, tc.expected)
			if a.session != nil || b.session != nil || !errors.Is(a.err, m.ErrDenied) || !errors.Is(b.err, m.ErrDenied) {
				t.Fatalf("client %v, server %v", a.err, b.err)
			}
		})
	}
	check(t, p.server.RevokeClient(ctx, p.client.Peer().ID))
	a, b := reversePair(t, p, target, p.client.Peer().ID)
	if !errors.Is(a.err, m.ErrDenied) || !errors.Is(b.err, m.ErrDenied) {
		t.Fatal(a.err, b.err)
	}
	check(t, p.server.TrustClient(ctx, p.client.Peer(), ""))
	check(t, p.client.RevokeMachine(ctx, target))
	a, b = reversePair(t, p, target, p.client.Peer().ID)
	if !errors.Is(a.err, m.ErrDenied) || b.err == nil {
		t.Fatal(a.err, b.err)
	}
}

func TestReverseRejectsDirectProtocol(t *testing.T) {
	p := paired(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() { _, err := Server(ctx, b, p.server, target); done <- err }()
	_, err := ReverseClient(ctx, a, p.client)
	if other := <-done; err == nil || other == nil || ctx.Err() != nil {
		t.Fatal(err, other)
	}
}
