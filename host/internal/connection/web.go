//go:build darwin || linux

package connection

import (
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"time"

	"github.com/acentricai/projects/internal/link/computer"
	"github.com/acentricai/projects/internal/link/transport"
	"github.com/coder/websocket"
)

func (c *Connection) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /connection", c.serveCore)
	mux.HandleFunc("GET /hosts/{machine}", c.forward)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Header["Origin"]; ok {
			http.Error(w, "browser connections are disabled", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (c *Connection) serveCore(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(-1)
	ctx := r.Context()
	session, err := transport.Server(ctx, websocket.NetConn(ctx, ws, websocket.MessageBinary), c.local, c.local.Peer().MachineID())
	if err != nil {
		return
	}
	defer session.Close()
	peer := session.Peer()
	c.mu.Lock()
	if c.lock == nil || session.Recheck(ctx) != nil {
		c.mu.Unlock()
		return
	}
	c.sessions[session] = peer.ID
	c.mu.Unlock()
	defer func() { c.mu.Lock(); delete(c.sessions, session); c.mu.Unlock() }()
	_ = computer.Serve(ctx, session, service{c, peer})
}

// The Host itself authenticates Core. Forward the upgrade and the opaque
// byte stream, never opening a second encrypted session on its behalf.
func (c *Connection) forward(w http.ResponseWriter, r *http.Request) {
	var socket string
	c.mu.Lock()
	for _, m := range c.members {
		if m.child != nil && string(m.Host.ID) == r.PathValue("machine") {
			socket = m.child.address()
			break
		}
	}
	c.mu.Unlock()
	if socket == "" {
		http.NotFound(w, r)
		return
	}
	proxy := httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Scheme = "http"
			p.Out.URL.Host = "localhost"
			p.Out.URL.Path = "/"
			p.Out.URL.RawPath = ""
		},
		Transport: &http.Transport{DisableKeepAlives: true, ResponseHeaderTimeout: 10 * time.Second, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", socket)
		}},
	}
	proxy.ServeHTTP(w, r)
}
