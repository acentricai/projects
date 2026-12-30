//go:build darwin || linux

package remote

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"

	m "github.com/acentricai/projects/internal/link"
)

// Exercise canceled accept streams and stale handles at the RPC boundary.
// Real socket replacement and cleanup are tested with the Host daemon.
type endpointHost struct {
	Host
	dir string
}

func (h endpointHost) Listen(_ context.Context, name string) (net.Listener, error) {
	return net.Listen("unix", h.dir+"/"+name)
}

func TestAbandonedAccept(t *testing.T) {
	// Keep the socket path short even with a long TMPDIR.
	dir, err := os.MkdirTemp("/tmp", "link-")
	check(t, err)
	defer os.RemoveAll(dir)
	ctx, stop := context.WithTimeout(t.Context(), 4*time.Second)
	defer stop()
	c := connect(t, endpointHost{host(t), dir})
	ln, err := c.Listen(ctx, "quiet")
	check(t, err)
	defer ln.Close()
	q := request{Op: "accept", Handle: ln.(*endpointListener).handle}
	abandoned, cancel := context.WithCancel(ctx)
	op, err := c.begin(abandoned, q)
	check(t, err)
	cancel()
	expect(t, op.err(readValue(op, &struct{}{})), context.Canceled)
	op.finish()
	// A later reply shows that the cancellation has reached the Host.
	_, err = c.Bash(ctx, "true", m.RunOptions{ID: "ok"})
	check(t, err)
	local, err := net.DialTimeout("unix", ln.Addr().String(), time.Second)
	check(t, err)
	defer local.Close()
	_, err = io.WriteString(local, "x")
	check(t, err)
	// The abandoned request must not have consumed the connection.
	next, err := c.connect(ctx, q, &struct{}{})
	check(t, err)
	defer next.finish()
	check(t, next.SetReadDeadline(time.Now().Add(time.Second)))
	var b [1]byte
	_, err = io.ReadFull(next, b[:])
	check(t, err)
	if b[0] != 'x' {
		t.Fatal("wrong data")
	}

	check(t, ln.Close())
	// The Host may still be removing the listener when Close returns.
	for {
		_, err = c.connect(ctx, q, &struct{}{})
		if !errors.Is(err, m.ErrUnavailable) {
			break
		}
	}
	expect(t, err, m.ErrNotFound)
}
