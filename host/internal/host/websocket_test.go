package host

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/remote"
	"github.com/acentricai/projects/internal/link/transport"
	"github.com/coder/websocket"
)

func TestHostRejectsRedirect(t *testing.T) {
	h := testHost(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) != 1 || r.Header.Get("X-Machine-Id") != string(h.Info().ID) {
			t.Error("redirected or missing host ID")
			http.Error(w, "bad request", 400)
			return
		}
		http.Redirect(w, r, "/private", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	c := config{Machine: h.Info().ID, Route: Route{"reverse-ws", "ws" + strings.TrimPrefix(srv.URL, "http")}}
	serveOutbound(t.Context(), c, h)
	if calls.Load() != 1 {
		t.Fatalf("expected one request, got %d", calls.Load())
	}
}

func TestHostWebSocket(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	h := testHost(t)
	core, err := identity.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := core.TrustMachine(ctx, h.Info().ID, h.Identity().Peer(), "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.Identity().TrustClient(ctx, core.Peer(), "core"); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() { done <- serveWebSocket(ctx, ln, h) }()
	defer func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	addr := ln.Addr().String()
	url := "ws://" + addr + "/arbitrary"
	for _, origins := range [][]string{{"http://" + addr}, {"", "https://example.test"}} {
		ws, res, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": origins}})
		if ws != nil {
			ws.CloseNow()
		}
		if err == nil || res == nil || res.StatusCode != http.StatusForbidden {
			t.Fatalf("browser Origin not refused: %v", err)
		}
	}
	ws, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	session, err := transport.Client(ctx, conn, core, h.Info().ID)
	if err != nil {
		t.Fatal(err)
	}
	client, err := remote.NewClient(ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	port := uint16(ln.Addr().(*net.TCPAddr).Port)
	if _, err := client.DialLoopback(ctx, port); !errors.Is(err, link.ErrDenied) {
		t.Fatalf("did not reserve control port: %v", err)
	}
}
