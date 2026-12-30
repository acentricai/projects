//go:build darwin || linux

package linktest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/acentricai/projects/host/internal/daemon"
	m "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/remote"
	"github.com/acentricai/projects/internal/link/transport"
)

// Use the real supervisor even when running under -race.
func TestMain(main *testing.M) {
	if handled, err := daemon.RunHelper(); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	os.Exit(main.Run())
}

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

func host(t *testing.T) *daemon.Daemon {
	t.Helper()
	d, err := daemon.OpenEmbedded(t.TempDir())
	check(t, err)
	t.Cleanup(func() { check(t, d.Close()) })
	return d
}

func sessions(t *testing.T, d remote.Host) (*transport.Session, *transport.Session) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	id := enrolled(t, d)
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

func connect(t *testing.T, d remote.Host) *remote.Client {
	t.Helper()
	client, server := sessions(t, d)
	done := make(chan error, 1)
	go func() { done <- remote.Serve(context.Background(), server, d) }()
	t.Cleanup(func() {
		client.Close()
		select {
		case err := <-done:
			check(t, err)
		case <-time.After(4 * time.Second):
			t.Error("remote.Serve did not release session")
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	c, err := remote.NewClient(ctx, client)
	check(t, err)
	if c.Info() != d.Info() {
		t.Fatal("machine info mismatch", c.Info(), d.Info())
	}
	return c
}

func readAll(t *testing.T, r io.ReadCloser) []byte {
	t.Helper()
	defer r.Close()
	data, err := io.ReadAll(r)
	check(t, err)
	return data
}

func readExact(t *testing.T, r io.Reader, want string) {
	t.Helper()
	b := make([]byte, len(want))
	_, err := io.ReadFull(r, b)
	check(t, err)
	if string(b) != want {
		t.Fatalf("got %q, want %q", b, want)
	}
}

func enrolled(t *testing.T, hosts ...remote.Host) *identity.Identity {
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

// put writes a file without conditions.
func put(ctx context.Context, files m.Files, path string, src io.Reader) error {
	_, err := files.WriteFile(ctx, path, src, m.WriteOptions{})
	return err
}
