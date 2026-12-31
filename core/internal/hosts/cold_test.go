package hosts

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/remote"
	"github.com/acentricai/projects/internal/link/transport"
	"github.com/coder/websocket"
)

// Model a shared edge: a short burst can cost every Machine a minute,
// even if each Host is listening by the second attempt. Only the local
// test server imposes this threshold; it's not a provider contract.
func TestConcurrentColdRoutes(t *testing.T) {
	t.Parallel()
	coldRoutes(t, 6, 0, 9*time.Second)
}

// A single wake must not wait behind an idle reconnect's long backoff.
// Boat returns a changed generation two seconds into a ten-second start.
func TestSingleColdRoute(t *testing.T) {
	t.Parallel()
	coldRoutes(t, 1, 10*time.Second, 12*time.Second)
}

func coldRoutes(t *testing.T, count int, listenAfter, timeout time.Duration) {
	t.Helper()
	opened := make(chan id.Host, count*2)
	serve := func(ctx context.Context, h id.Host, l net.Listener) error {
		select {
		case opened <- h:
		case <-ctx.Done():
			return ctx.Err()
		}
		_, err := l.Accept()
		return err
	}
	s := service(t, storetest.Dir(t), Endpoints{Tools: serve, Network: serve})
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	keys := map[string]*identity.Identity{}
	for i := range count {
		key, err := identity.Open(t.TempDir())
		check(t, err)
		check(t, key.TrustClient(ctx, s.key.Peer(), "core"))
		keys[fmt.Sprintf("/sandbox-%d", i)] = key
	}
	startTime := time.Now()
	var mu sync.Mutex
	var calls []time.Time
	var limited bool
	var stale int
	checking := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		now := time.Now()
		calls = append(calls, now)
		if len(calls) > 10 && now.Sub(calls[len(calls)-11]) < time.Second {
			limited = true
		}
		throttle := limited
		old := r.URL.Query().Get("_generation") == "1"
		tried := checking[r.URL.Path]
		if !old {
			checking[r.URL.Path] = true
		} else if tried {
			stale++
		}
		mu.Unlock()
		switch {
		case throttle:
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		case old:
			w.WriteHeader(http.StatusGone)
			return
		case !tried || now.Sub(startTime) < listenAfter:
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		key := keys[r.URL.Path]
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		session, err := transport.Server(ctx, websocket.NetConn(ctx, ws, websocket.MessageBinary), key, key.Peer().MachineID())
		if err == nil {
			host := &testHost{key: key, network: make(chan struct{})}
			close(host.network)
			_ = remote.Serve(ctx, session, host)
		}
	}))
	defer srv.Close()
	base := "ws" + strings.TrimPrefix(srv.URL, "http")
	start := make(chan struct{})
	done := make(chan error, count)
	for path, key := range keys {
		url := base + path + "?_generation="
		h := register(t, s, key.Peer().PublicKey, url+"1")
		go func(h id.Host) { <-start; done <- s.RefreshBoat(ctx, h, url+"2") }(h)
	}
	if listenAfter > 0 {
		<-time.After(time.Until(startTime.Add(2 * time.Second)))
	}
	close(start)
	var failures int
	for range count {
		if <-done != nil {
			failures++
		}
	}
	if failures == 0 {
		for range 2 * count {
			select {
			case <-ctx.Done():
				t.Fatal("timed out waiting for live Host endpoints")
			case <-opened:
			}
		}
		for _, st := range s.List() {
			if !st.Ready {
				t.Fatal(st)
			}
		}
	}
	mu.Lock()
	defer mu.Unlock()
	t.Logf("%d attempts for %d Hosts in %v", len(calls), count, time.Since(startTime))
	if stale > 0 {
		t.Errorf("%d dials on the old route during pin checks", stale)
	}
	if limited || failures != 0 {
		t.Fatalf("%d attempts in %v, limited=%v, %d of %d routes failed", len(calls), time.Since(startTime), limited, failures, count)
	}
}
