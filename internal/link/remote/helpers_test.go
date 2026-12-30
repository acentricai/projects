//go:build darwin || linux

package remote

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	m "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/linktest"
	"github.com/acentricai/projects/internal/link/transport"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func expect(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

type fakeHost struct {
	*linktest.Machine
	id *identity.Identity
}

func host(t *testing.T) *fakeHost {
	t.Helper()
	id, err := identity.Open(t.TempDir())
	check(t, err)
	return &fakeHost{new(linktest.Machine), id}
}

func (h *fakeHost) Identity() *identity.Identity { return h.id }
func (h *fakeHost) Info() m.Info {
	info := h.Machine.Info()
	info.ID = h.id.Peer().MachineID()
	return info
}

func sessions(t *testing.T, id *identity.Identity, d Host) (*transport.Session, *transport.Session) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	left, right := net.Pipe()
	var server *transport.Session
	ready := make(chan error, 1)
	go func() {
		var err error
		server, err = transport.Server(ctx, right, d.Identity(), d.Info().ID)
		ready <- err
	}()
	client, err := transport.Client(ctx, left, id, d.Info().ID)
	check(t, err)
	t.Cleanup(func() { client.Close() })
	check(t, <-ready)
	t.Cleanup(func() { server.Close() })
	return client, server
}

func connect(t *testing.T, d Host) *Client {
	t.Helper()
	client, server := sessions(t, enrolled(t, d), d)
	done := make(chan error, 1)
	go func() { done <- Serve(context.Background(), server, d) }()
	t.Cleanup(func() {
		client.Close()
		select {
		case err := <-done:
			check(t, err)
		case <-time.After(4 * time.Second):
			t.Error("Serve did not release session")
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	c, err := NewClient(ctx, client)
	check(t, err)
	if c.Info() != d.Info() {
		t.Fatal("machine info mismatch", c.Info(), d.Info())
	}
	return c
}

func enrolled(t *testing.T, hosts ...Host) *identity.Identity {
	t.Helper()
	id, err := identity.Open(t.TempDir())
	check(t, err)
	for _, d := range hosts {
		check(t, d.Identity().TrustClient(t.Context(), id.Peer(), "core"))
		check(t, id.TrustMachine(t.Context(), d.Info().ID, d.Identity().Peer(), ""))
	}
	return id
}

func background(f func() error) <-chan error {
	ch := make(chan error, 1)
	go func() { ch <- f() }()
	return ch
}

func await[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for connection")
	}
	panic("unreachable")
}
