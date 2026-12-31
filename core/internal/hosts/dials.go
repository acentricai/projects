package hosts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/internal/link"
	"github.com/coder/websocket"
)

// Space starts, not completions. A slow WebSocket handshake must not hold
// up other Machines. One FIFO for the whole Core also spreads retries after
// a common cooldown. Inbound personal computers don't use it.
const dialSpacing = 125 * time.Millisecond

type dialPace struct {
	turn chan struct{}
	next time.Time
}

func (p *dialPace) forHost(h id.Host) *boatDials {
	return &boatDials{host: h, pace: p, turn: make(chan struct{}, 1)}
}

func (p *dialPace) wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case p.turn <- struct{}{}:
	}
	defer func() { <-p.turn }()
	if err := waitUntil(ctx, p.next); err != nil {
		return err
	}
	p.next = time.Now().Add(dialSpacing)
	return nil
}

func waitUntil(ctx context.Context, at time.Time) error {
	if delay := time.Until(at); delay > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
	return ctx.Err()
}

// The saved-route reconnect and the new-generation pin check take turns
// on the same Host. Neither gets to ignore the other's Retry-After. A
// response from one unverified endpoint cannot lock out other Hosts.
type boatDials struct {
	host   id.Host
	pace   *dialPace
	turn   chan struct{}
	retry  time.Time
	status int
}

func (d *boatDials) acquire(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case d.turn <- struct{}{}:
		return nil
	}
}

func (d *boatDials) release() { <-d.turn }

func (d *boatDials) connect(ctx context.Context, endpoint string) (net.Conn, error) {
	if err := d.acquire(ctx); err != nil {
		return nil, err
	}
	defer d.release()
	return d.open(ctx, endpoint)
}

// Keep only the status. The provider URL, body and raw WebSocket error can
// all contain credentials.
type handshakeStatus int

func (s handshakeStatus) Error() string { return fmt.Sprintf("Host WebSocket: HTTP %d", int(s)) }
func (s handshakeStatus) Unwrap() error { return link.ErrOffline }

func retryAt(now time.Time, value string) time.Time {
	if seconds, err := strconv.ParseUint(value, 10, 31); err == nil {
		return now.Add(time.Duration(seconds) * time.Second)
	}
	at, _ := http.ParseTime(value)
	return at
}

// Caller owns the Host turn, never a service or database lock.
func (d *boatDials) open(ctx context.Context, endpoint string) (net.Conn, error) {
	err := waitUntil(ctx, d.retry)
	if err == nil {
		err = d.pace.wait(ctx)
	}
	if err != nil {
		if d.status != 0 {
			err = errors.Join(err, handshakeStatus(d.status))
		}
		return nil, err
	}
	// A redirect could disclose the provider's private URL.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ws, resp, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{HTTPClient: client})
	if err != nil {
		now := time.Now()
		d.retry = now.Add(time.Second)
		if resp == nil {
			d.status = 0
			return nil, link.ErrOffline
		}
		if at := retryAt(now, resp.Header.Get("Retry-After")); at.After(d.retry) {
			d.retry = at
		}
		// One log per status change, not one per retry on a sleeping sandbox.
		if d.status != resp.StatusCode {
			d.status = resp.StatusCode
			slog.Warn("Machine Host WebSocket refused", "host", d.host, "status", d.status, "retry_ms", d.retry.Sub(now).Milliseconds())
		}
		return nil, handshakeStatus(resp.StatusCode)
	}
	d.status = 0
	ws.SetReadLimit(-1)
	return websocket.NetConn(context.WithoutCancel(ctx), ws, websocket.MessageBinary), nil
}
