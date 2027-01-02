//go:build darwin || linux

package host

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/acentricai/projects/internal/link/remote"
	"github.com/acentricai/projects/internal/link/transport"
	"github.com/coder/websocket"
)

// Personal computers initiate the connection through Core's HTTPS origin.
// Both installation pins are verified by the link inside that connection.
func maintainWebSocket(ctx context.Context, c config, d *linkedHost) error {
	delay := time.Second
	for ctx.Err() == nil {
		started := time.Now()
		serveOutbound(ctx, c, d)
		if time.Since(started) > time.Minute {
			delay = time.Second
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
			delay = min(delay*2, 30*time.Second)
		}
	}
	return ctx.Err()
}

func serveOutbound(ctx context.Context, c config, d *linkedHost) {
	setup, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(setup, c.Address, &websocket.DialOptions{
		HTTPClient: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		HTTPHeader: http.Header{"X-Machine-Id": {string(c.Machine)}},
	})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(-1)
	conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	session, err := transport.ReverseServer(setup, conn, d.Identity(), c.Machine, c.Core)
	if err != nil {
		return
	}
	cancel()
	_ = remote.Serve(ctx, session, d)
}

// Boat exposes the Host listener over HTTPS. The WebSocket still needs
// an authenticated session inside it, just as on outbound connections.
func serveWebSocket(ctx context.Context, ln net.Listener, d *linkedHost) error {
	if addr, ok := ln.Addr().(*net.TCPAddr); ok {
		release, err := d.ReserveControlPort(uint16(addr.Port))
		if err != nil {
			return err
		}
		defer release()
	}
	srv := http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, origin := range r.Header.Values("Origin") {
				if origin != "" {
					http.Error(w, "browser connections are disabled", http.StatusForbidden)
					return
				}
			}
			ws, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer ws.CloseNow()
			// The link frames and limits messages inside the byte stream.
			ws.SetReadLimit(-1)
			conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
			setup, cancel := context.WithTimeout(ctx, 10*time.Second)
			session, err := transport.Server(setup, conn, d.Identity(), d.Info().ID)
			cancel()
			if err != nil {
				return
			}
			_ = remote.Serve(ctx, session, d)
		}),
	}
	stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
	defer stop()
	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return ctx.Err()
	}
	return err
}
