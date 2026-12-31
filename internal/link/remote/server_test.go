//go:build darwin || linux

package remote

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	m "github.com/acentricai/projects/internal/link"
)

func TestSessionBinding(t *testing.T) {
	ctx := t.Context()
	d := host(t)
	client, server := sessions(t, enrolled(t, d), d)
	_, err := NewClient(ctx, server)
	expect(t, err, m.ErrInvalid)
	expect(t, Serve(ctx, client, d), m.ErrInvalid)
	expect(t, Serve(ctx, server, host(t)), m.ErrDenied)
}

func TestBadRequestsAreIsolated(t *testing.T) {
	ctx := t.Context()
	c := connect(t, host(t))
	expect(t, c.action(ctx, request{Op: "unknown"}), m.ErrInvalid)
	expect(t, c.action(ctx, request{Op: "input", Handle: "gone"}), m.ErrDetached)
	for _, raw := range [][]byte{
		{7, 0, 0, 0, 0}, {valueFrame, 255, 255, 255, 255}, {valueFrame, 0, 0, 0, 1, 255},
		{valueFrame, 0, 0, 0, 4, 1}, {endFrame, 0, 0, 0, 1},
	} {
		st, err := c.session.OpenStream(ctx)
		check(t, err)
		check(t, st.SetDeadline(time.Now().Add(time.Second)))
		_, err = st.Write(raw)
		check(t, err)
		check(t, st.CloseWrite())
		expect(t, readValue(st, &struct{}{}), m.ErrInvalid)
		st.Close()
	}
	_, err := c.Bash(ctx, "true", m.RunOptions{ID: "ok"})
	check(t, err)
}

func TestInterruptedTransfer(t *testing.T) {
	var buf bytes.Buffer
	check(t, writeFrame(&buf, dataFrame, []byte("partial")))
	data, err := io.ReadAll(&chunks{src: &buf})
	if string(data) != "partial" || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(data, err)
	}
	check(t, writeFrame(&buf, dataFrame, []byte("hello")))
	check(t, sendError(&buf, m.ErrDenied))
	data, err = io.ReadAll(&chunks{src: &buf})
	if string(data) != "hello" || !errors.Is(err, m.ErrDenied) {
		t.Fatal(data, err)
	}
}

type blockedHost struct {
	Host
	started, stopped chan struct{}
}

func (h blockedHost) Stat(ctx context.Context, _ string) (m.FileInfo, error) {
	close(h.started)
	<-ctx.Done()
	close(h.stopped)
	return m.FileInfo{}, ctx.Err()
}

func TestClientCancellationReachesServer(t *testing.T) {
	h := blockedHost{host(t), make(chan struct{}), make(chan struct{})}
	c := connect(t, h)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := c.Stat(ctx, "/file"); result <- err }()
	select {
	case <-h.started:
	case <-time.After(3 * time.Second):
		t.Fatal("missing request")
	}
	cancel()
	expect(t, <-result, context.Canceled)
	select {
	case <-h.stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("handler still running")
	}
	_, err := c.Bash(t.Context(), "true", m.RunOptions{ID: "ok"})
	check(t, err)
}

// A session that the host ends is a disconnect to its callers, never the
// cancellation of their own requests.
func TestServeShutdownIsOffline(t *testing.T) {
	d := host(t)
	id := enrolled(t, d)
	for range 300 {
		h := blockedHost{d, make(chan struct{}), make(chan struct{})}
		client, server := sessions(t, id, h)
		ctx, cancel := context.WithCancel(t.Context())
		done := background(func() error { return Serve(ctx, server, h) })
		c, err := NewClient(ctx, client)
		check(t, err)
		result := background(func() error { _, err := c.Stat(t.Context(), "/file"); return err })
		await(t, h.started)
		cancel()
		expect(t, await(t, result), m.ErrOffline)
		expect(t, await(t, done), context.Canceled)
		c.Close()
	}
}

// A valid session cannot introduce a different Machine through an info reply.
func TestClientRejectsForeignInfo(t *testing.T) {
	d := host(t)
	client, server := sessions(t, enrolled(t, d), d)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	done := background(func() error { _, err := NewClient(ctx, client); return err })
	st, err := server.AcceptStream(ctx)
	check(t, err)
	defer st.Close()
	check(t, st.SetDeadline(time.Now().Add(time.Second)))
	var q request
	check(t, readValue(st, &q))
	if q.Op != "info" {
		t.Fatal("expected info request")
	}
	info := d.Info()
	info.ID = "foreign"
	check(t, writeValue(st, info))
	expect(t, await(t, done), m.ErrDenied)
	await(t, client.Done())
}

func TestNotSentRequiresLocalProof(t *testing.T) {
	h := host(t)
	h.AfterStart = func(context.Context, m.CommandID) error { return m.ErrNotSent }
	c := connect(t, h)
	// Even a reply containing the same error must not grant retry rights.
	_, err := c.Bash(t.Context(), "true", m.RunOptions{ID: "accepted"})
	expect(t, err, m.ErrOffline)
	if errors.Is(err, m.ErrNotSent) || h.Starts() != 1 {
		t.Fatal(err, h.Starts())
	}
	check(t, c.Close())
	_, err = c.Bash(t.Context(), "true", m.RunOptions{ID: "offline"})
	expect(t, err, m.ErrNotSent)
	expect(t, err, m.ErrOffline)
}
