package hosts

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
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

func (p *dialPace) forHost(h id.Host) *hostDials {
	return &hostDials{host: h, pace: p}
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

// The saved-route reconnect and the replacement pin check take turns
// on the same Host. Only a pin check can interrupt a saved-route dial.
type hostDials struct {
	host id.Host
	pace *dialPace

	mu          sync.Mutex
	done        chan struct{}
	interrupt   context.CancelFunc
	neededUntil time.Time

	// Accessed only by the caller holding the turn.
	route        [sha256.Size]byte
	retry        time.Time
	status       int
	passiveAfter time.Time
}

// A pin check passes nil. Wait for the interrupted dial to unwind so there
// is still only one request in flight. Never hold mu over network I/O.
func (d *hostDials) acquire(ctx context.Context, interrupt context.CancelFunc) error {
	for ctx.Err() == nil {
		d.mu.Lock()
		done := d.done
		if done == nil {
			d.done, d.interrupt = make(chan struct{}), interrupt
			d.mu.Unlock()
			return nil
		}
		if interrupt == nil && d.interrupt != nil {
			d.interrupt()
		}
		d.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
		}
	}
	return ctx.Err()
}

func (d *hostDials) release() {
	d.mu.Lock()
	close(d.done)
	d.done, d.interrupt = nil, nil
	d.mu.Unlock()
}

// A wake, lease renewal or install needs the saved route even if it was
// redirecting while idle. Keep ordinary retries available through the wake
// window. This never overrides Retry-After or the shared dial budget.
func (d *hostDials) demand() {
	d.mu.Lock()
	d.neededUntil = time.Now().Add(90 * time.Second)
	d.mu.Unlock()
}

func (d *hostDials) connect(ctx context.Context, endpoint string) (net.Conn, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := d.acquire(ctx, cancel); err != nil {
		return nil, err
	}
	defer d.release()
	// A sleeping sandbox may redirect. Don't spend the fleet's request
	// allowance on the same redirect every time the link worker retries.
	if d.status == http.StatusFound && time.Now().Before(d.passiveAfter) {
		d.mu.Lock()
		needed := time.Now().Before(d.neededUntil)
		d.mu.Unlock()
		if !needed {
			return nil, handshakeStatus(http.StatusFound)
		}
	}
	return d.open(ctx, endpoint, false)
}

// Keep only the status. The provider URL, body and raw WebSocket error can
// all contain credentials.
type handshakeStatus int

func (s handshakeStatus) Error() string { return fmt.Sprintf("Host WebSocket: HTTP %d", int(s)) }
func (s handshakeStatus) Unwrap() error { return link.ErrOffline }

func retryAt(now time.Time, value string) time.Time {
	// This advice comes from an unverified endpoint. Never let it lock a
	// Host out indefinitely, even on overflow or a bad server clock.
	const limit = 2 * time.Minute
	seconds, err := strconv.ParseUint(value, 10, 64)
	if err == nil || errors.Is(err, strconv.ErrRange) {
		return now.Add(time.Duration(min(seconds, uint64(limit/time.Second))) * time.Second)
	}
	at, _ := http.ParseTime(value)
	if at.After(now.Add(limit)) {
		return now.Add(limit)
	}
	return at
}

// Caller owns the Host turn, never a service or database lock.
func (d *hostDials) open(ctx context.Context, endpoint string, checking bool) (net.Conn, error) {
	// Keep an opaque marker, not a second copy of the private URL.
	route := sha256.Sum256([]byte(endpoint))
	// Only a pin check can override a cooldown. An old unavailable
	// service doesn't delay its replacement, but an explicit rate limit
	// (429) can cover both routes. A retry of the same check still waits.
	if checking && route != d.route && d.status != http.StatusTooManyRequests {
		d.retry, d.status = time.Time{}, 0
	}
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
		if ctx.Err() != nil && resp == nil {
			return nil, ctx.Err()
		}
		d.route = route
		now := time.Now()
		d.retry = now.Add(time.Second)
		if resp == nil {
			d.status = 0
			return nil, link.ErrOffline
		}
		if at := retryAt(now, resp.Header.Get("Retry-After")); at.After(d.retry) {
			d.retry = at
		}
		if resp.StatusCode == http.StatusFound && !checking {
			d.passiveAfter = now.Add(5 * time.Minute)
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
