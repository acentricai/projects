package hosts

import (
	"context"
	"net"
	"net/http"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/remote"
	"github.com/coder/websocket"
)

// The header selects a candidate registration only. Accept independently
// verifies its key, the machine selector and the reported machine ID.
func (s *Service) ReverseWebSocket(w http.ResponseWriter, r *http.Request) {
	_, tcp := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	b := s.binding(id.Host(r.Header.Get("X-Machine-Id")))
	if !tcp || b == nil || !b.reverse || len(r.Header.Values("X-Machine-Id")) != 1 {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	for _, origin := range r.Header.Values("Origin") {
		if origin != "" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
	}
	select {
	case s.pending <- struct{}{}:
		defer func() { <-s.pending }()
	default:
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	ws.SetReadLimit(-1)
	_ = b.machine.Accept(websocket.NetConn(s.ctx, ws, websocket.MessageBinary))
}

func websocketDialer(endpoint string) remote.Dialer {
	// A redirect could disclose the provider's private URL.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return func(ctx context.Context) (net.Conn, error) {
		ws, _, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{HTTPClient: client})
		if err != nil {
			return nil, link.ErrOffline
		}
		ws.SetReadLimit(-1)
		return websocket.NetConn(context.WithoutCancel(ctx), ws, websocket.MessageBinary), nil
	}
}
