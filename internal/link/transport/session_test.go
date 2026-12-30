//go:build darwin || linux

package transport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	m "github.com/acentricai/projects/internal/link"
)

func streams(t *testing.T, from, to *Session) (Stream, Stream) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	a, err := from.OpenStream(ctx)
	check(t, err)
	b, err := to.AcceptStream(ctx)
	check(t, err)
	deadline := time.Now().Add(6 * time.Second)
	check(t, a.SetDeadline(deadline))
	check(t, b.SetDeadline(deadline))
	return a, b
}

func exchange(t *testing.T, from, to *Session, data []byte) {
	t.Helper()
	a, b := streams(t, from, to)
	defer a.Close()
	defer b.Close()
	done := make(chan error, 1)
	go func() {
		_, err := a.Write(data)
		if err == nil {
			err = a.CloseWrite()
		}
		done <- err
	}()
	got, err := io.ReadAll(b)
	check(t, err)
	check(t, <-done)
	if !bytes.Equal(got, data) {
		t.Fatalf("stream mismatch: got %d, want %d bytes", len(got), len(data))
	}
	_, err = io.WriteString(b, "ok")
	check(t, err)
	check(t, b.CloseWrite())
	reply, err := io.ReadAll(a)
	check(t, err)
	if string(reply) != "ok" {
		t.Fatalf("response after half-close: %q", reply)
	}
}

func TestBinaryDuplex(t *testing.T) {
	c, s := pair(t, paired(t))
	exchange(t, c, s, bytes.Repeat([]byte{0, 1, 0xff, 0x80}, 2<<20))
	exchange(t, s, c, []byte("server-initiated stream"))
}

func TestConcurrentStreams(t *testing.T) {
	client, server := pair(t, paired(t))
	const count = 200
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	// Keep all streams open at once before the server starts replying.
	for i := range count {
		wg.Go(func() {
			s, err := client.OpenStream(ctx)
			if err != nil {
				t.Error(err)
				return
			}
			defer s.Close()
			deadline, _ := ctx.Deadline()
			s.SetDeadline(deadline)
			msg := fmt.Sprintf("stream-%d", i)
			if _, err := io.WriteString(s, msg); err != nil {
				t.Error(err)
				return
			}
			if err := s.CloseWrite(); err != nil {
				t.Error(err)
				return
			}
			got, err := io.ReadAll(s)
			if err != nil || string(got) != msg {
				t.Errorf("%s got %q: %v", msg, got, err)
			}
		})
	}
	var accepted []Stream
	for range count {
		s, err := server.AcceptStream(ctx)
		check(t, err)
		accepted = append(accepted, s)
	}
	for _, s := range accepted {
		wg.Go(func() {
			defer s.Close()
			if _, err := io.Copy(s, s); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}

func TestBackpressureAndReset(t *testing.T) {
	client, server := pair(t, paired(t))
	a, b := streams(t, client, server)
	result := make(chan error, 1)
	go func() { _, err := a.Write(make([]byte, 4<<20)); result <- err }()
	_, err := io.ReadFull(b, make([]byte, 1))
	check(t, err)
	// Stop consuming this stream. An unrelated interactive request must
	// still complete while the bulk writer is waiting for window credit.
	exchange(t, client, server, []byte("interactive"))
	select {
	case err := <-result:
		t.Fatalf("writer bypassed flow control: %v", err)
	default:
	}
	check(t, b.Reset())
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("reset did not interrupt write")
		}
	case <-time.After(time.Second):
		t.Fatal("reset left a blocked writer")
	}
	exchange(t, client, server, []byte("still connected"))
}

func TestCanceledOperations(t *testing.T) {
	client, server := pair(t, paired(t))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := client.OpenStream(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer stop()
	if _, err := server.AcceptStream(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	a, b := streams(t, client, server)
	defer a.Close()
	defer b.Close()
	check(t, a.SetReadDeadline(time.Now().Add(25*time.Millisecond)))
	_, err := a.Read(make([]byte, 1))
	var timeout net.Error
	if !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("read deadline: %v", err)
	}
	check(t, a.SetReadDeadline(time.Time{}))
	_, err = b.Write([]byte{1})
	check(t, err)
	_, err = io.ReadFull(a, make([]byte, 1))
	check(t, err)
	done := make(chan error, 1)
	go func() { _, err := a.Read(make([]byte, 1)); done <- err }()
	check(t, b.Reset())
	select {
	case err := <-done:
		if err == nil || err == io.EOF {
			t.Fatalf("unexpected reset: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("reset left a blocked reader")
	}
	exchange(t, server, client, []byte("next stream"))
}

func waitClosed(t *testing.T, s *Session) {
	t.Helper()
	select {
	case <-s.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("session did not close")
	}
	if _, err := s.OpenStream(t.Context()); !errors.Is(err, m.ErrOffline) {
		t.Fatalf("closed session: %v", err)
	}
	check(t, s.Close())
}

func TestConnectionLoss(t *testing.T) {
	a, b := net.Pipe()
	c, s := handshake(t, paired(t), a, b, target, defaults(), defaults())
	check(t, c.err)
	check(t, s.err)
	from, to := streams(t, c.session, s.session)
	interrupted := make(chan error, 3)
	go func() { _, err := to.Read(make([]byte, 1)); interrupted <- err }()
	go func() { _, err := from.Read(make([]byte, 1)); interrupted <- err }()
	go func() { _, err := s.session.AcceptStream(t.Context()); interrupted <- err }()
	check(t, a.Close())
	waitClosed(t, c.session)
	waitClosed(t, s.session)
	for range 3 {
		select {
		case err := <-interrupted:
			if err == nil {
				t.Fatal("pending operation succeeded")
			}
		case <-time.After(time.Second):
			t.Fatal("pending operation stuck after disconnect")
		}
	}
}

func TestRevokeDuringSession(t *testing.T) {
	p := paired(t)
	c, s := pair(t, p)
	a, _ := streams(t, c, s)
	check(t, p.server.RevokeClient(t.Context(), p.client.Peer().ID))
	if err := s.Recheck(t.Context()); !errors.Is(err, m.ErrDenied) {
		t.Fatal(err)
	}
	waitClosed(t, s)
	waitClosed(t, c)
	if _, err := a.Read(make([]byte, 1)); err == nil {
		t.Fatal("active stream survived revocation")
	}
}

func TestPeriodicPinCheck(t *testing.T) {
	p := paired(t)
	a, b := net.Pipe()
	cfg := defaults()
	cfg.recheck = 75 * time.Millisecond
	c, s := handshake(t, p, a, b, target, cfg, defaults())
	check(t, c.err)
	check(t, s.err)
	check(t, p.client.RevokeMachine(t.Context(), target))
	waitClosed(t, c.session)
	waitClosed(t, s.session)
}

// Drop packets silently without returning EOF or closing the connection.
type blackhole struct {
	net.Conn
	drop atomic.Bool
}

func (c *blackhole) Write(p []byte) (int, error) {
	if c.drop.Load() {
		return len(p), nil
	}
	return c.Conn.Write(p)
}

func TestHeartbeat(t *testing.T) {
	left, right := net.Pipe()
	a := &blackhole{Conn: left}
	cfg := defaults()
	cfg.mux.KeepAliveInterval = 75 * time.Millisecond
	cfg.mux.ConnectionWriteTimeout = 200 * time.Millisecond
	c, s := handshake(t, paired(t), a, right, target, cfg, defaults())
	check(t, c.err)
	check(t, s.err)
	time.Sleep(250 * time.Millisecond)
	exchange(t, c.session, s.session, []byte("idle"))
	a.drop.Store(true)
	waitClosed(t, c.session)
	waitClosed(t, s.session)
}

// Simulate a forwarding service that only handles the raw byte stream.
func TestOpaqueForwarder(t *testing.T) {
	p := paired(t)
	client, left := net.Pipe()
	right, server := net.Pipe()
	defer left.Close()
	defer right.Close()
	var upstream, downstream bytes.Buffer
	var bridges sync.WaitGroup
	bridges.Go(func() { io.Copy(io.MultiWriter(&upstream, right), left) })
	bridges.Go(func() { io.Copy(io.MultiWriter(&downstream, left), right) })
	c, s := handshake(t, p, client, server, target, defaults(), defaults())
	check(t, c.err)
	check(t, s.err)
	data := []byte("private payload in a multiplexed stream")
	exchange(t, c.session, s.session, data)
	exchange(t, s.session, c.session, data)
	check(t, c.session.Close())
	check(t, s.session.Close())
	bridges.Wait()
	for _, wire := range [][]byte{upstream.Bytes(), downstream.Bytes()} {
		if len(wire) == 0 || bytes.Contains(wire, data) {
			t.Fatal("expected encrypted application traffic at forwarder")
		}
	}
}

func TestAdmissionOnNewStream(t *testing.T) {
	p := paired(t)
	c, s := pair(t, p)
	check(t, p.server.RevokeClient(t.Context(), p.client.Peer().ID))
	st, err := c.OpenStream(t.Context())
	check(t, err)
	defer st.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, err := s.AcceptStream(ctx); !errors.Is(err, m.ErrDenied) {
		t.Fatalf("expected revocation: %v", err)
	}
	waitClosed(t, c)
	waitClosed(t, s)
}

func TestStreamLimit(t *testing.T) {
	a, b := net.Pipe()
	cfg := defaults()
	cfg.mux.MaxIncomingStreams = 1
	c, s := handshake(t, paired(t), a, b, target, defaults(), cfg)
	check(t, c.err)
	check(t, s.err)
	first, peer := streams(t, c.session, s.session)
	defer first.Close()
	defer peer.Close()
	extra, err := c.session.OpenStream(t.Context())
	check(t, err)
	defer extra.Close()
	check(t, extra.SetDeadline(time.Now().Add(2*time.Second)))
	_, err = extra.Read(make([]byte, 1))
	var timeout net.Error
	if err == nil || (errors.As(err, &timeout) && timeout.Timeout()) {
		t.Fatalf("expected excess stream to be reset, got %v", err)
	}
	_, err = first.Write([]byte{42})
	check(t, err)
	var got [1]byte
	_, err = io.ReadFull(peer, got[:])
	check(t, err)
	if got[0] != 42 {
		t.Fatal("existing stream affected by limit")
	}
}

func TestCloseDuringIO(t *testing.T) {
	c, s := pair(t, paired(t))
	a, b := streams(t, c, s)
	blocked := make(chan error, 2)
	go func() { _, err := a.Write(make([]byte, 4<<20)); blocked <- err }()
	go func() { _, err := a.Read(make([]byte, 1)); blocked <- err }()
	_, err := io.ReadFull(b, make([]byte, 1))
	check(t, err)
	check(t, c.Close())
	waitClosed(t, c)
	waitClosed(t, s)
	for range 2 {
		select {
		case err := <-blocked:
			if err == nil {
				t.Fatal("unfinished operation succeeded")
			}
		case <-time.After(time.Second):
			t.Fatal("blocked after close")
		}
	}
}

func TestExpiringGrantClosesIdleSession(t *testing.T) {
	p := paired(t)
	ctx := t.Context()
	key := p.client.Peer()
	until := time.Now().Add(450 * time.Millisecond)
	check(t, p.server.TrustClientUntil(ctx, key, "temporary", until))
	c, s := pair(t, p)
	st, err := c.OpenStream(ctx)
	check(t, err)
	defer st.Close()
	incoming, err := s.AcceptStream(ctx)
	check(t, err)
	defer incoming.Close()
	select {
	case <-s.Done():
		if time.Now().Before(until) {
			t.Fatal("session closed before expiry")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("live session survived expiry")
	}
	if err := p.server.AuthorizeClient(ctx, key.PublicKey); !errors.Is(err, m.ErrDenied) {
		t.Fatal(err)
	}
	check(t, p.server.TrustClient(ctx, key, "restored"))
	pair(t, p)
}
