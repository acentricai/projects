package hosts

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/transport"
	"github.com/coder/websocket"
)

func servePin(ctx context.Context, w http.ResponseWriter, r *http.Request, key *identity.Identity) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	session, err := transport.Server(ctx, conn, key, key.Peer().MachineID())
	if err == nil {
		session.Close()
	}
}

func TestRoutePin(t *testing.T) {
	ctx := t.Context()
	s := service(t, storetest.Dir(t), Endpoints{Tools: idle})
	host, err := identity.Open(t.TempDir())
	check(t, err)
	wrong, err := identity.Open(t.TempDir())
	check(t, err)
	for _, key := range []*identity.Identity{host, wrong} {
		check(t, key.TrustClient(ctx, s.key.Peer(), "core"))
	}
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGone)
	}))
	defer old.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := host
		if r.URL.Path == "/wrong" {
			key = wrong
		}
		servePin(ctx, w, r, key)
	}))
	defer srv.Close()
	original := "ws" + strings.TrimPrefix(old.URL, "http") + "/old?port=7431"
	base := "ws" + strings.TrimPrefix(srv.URL, "http")
	next := base + "/new"
	h := register(t, s, host.Peer().PublicKey, original)
	before, err := s.records(ctx)
	check(t, err)
	for _, candidate := range []string{"", srv.URL, "ws://public.example", "wss://user@example.test", next + "#fragment"} {
		if err := s.RefreshRoute(ctx, h, candidate); !errors.Is(err, problem.Invalid) {
			t.Fatal("accepted an invalid route", err)
		}
	}
	reg := Registration{ID: h, PublicKey: wrong.Peer().PublicKey, Mode: "websocket", Endpoint: next}
	if _, err := s.RegisterInstall(ctx, reg); !errors.Is(err, problem.Conflict) {
		t.Fatal("accepted a different installer pin", err)
	}
	if err := s.RefreshRoute(ctx, h, base+"/wrong"); err == nil {
		t.Fatal("accepted a different pin")
	}
	records, err := s.records(ctx)
	check(t, err)
	if records[h].endpoint != original || records[h].epoch != before[h].epoch || !bytes.Equal(records[h].peer.PublicKey, host.Peer().PublicKey) {
		t.Fatal("replaced pin or route without proof")
	}
	check(t, s.RefreshRoute(ctx, h, next))
	current, err := s.records(ctx)
	check(t, err)
	if current[h].endpoint != next || current[h].epoch == records[h].epoch {
		t.Fatal("did not persist the verified change")
	}
}

// A check begun on an earlier enrollment cannot change its replacement,
// even if the same key was registered again in the meantime.
func TestStaleRouteCheck(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	s := service(t, storetest.Dir(t), Endpoints{Tools: idle})
	key, err := identity.Open(t.TempDir())
	check(t, err)
	check(t, key.TrustClient(ctx, s.key.Peer(), "core"))
	checking, resume := make(chan struct{}, 1), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/candidate" {
			w.WriteHeader(http.StatusGone)
			return
		}
		checking <- struct{}{}
		select {
		case <-resume:
			servePin(ctx, w, r, key)
		case <-ctx.Done():
		}
	}))
	defer srv.Close()
	defer cancel()
	base := "ws" + strings.TrimPrefix(srv.URL, "http")
	h := register(t, s, key.Peer().PublicKey, base+"/old")
	done := make(chan error, 1)
	go func() { done <- s.RefreshRoute(ctx, h, base+"/candidate") }()
	select {
	case <-checking:
	case <-ctx.Done():
		t.Fatal("pin check did not start")
	}
	check(t, s.Revoke(ctx, h))
	register(t, s, key.Peer().PublicKey, base+"/replacement")
	close(resume)
	if err := <-done; err == nil {
		t.Fatal("accepted a stale pin check")
	}
	current, err := s.records(ctx)
	check(t, err)
	if current[h].endpoint != base+"/replacement" {
		t.Fatal("stale route overwrote a new enrollment")
	}
}

// A saved route can hang instead of returning an error. The pin check
// must interrupt that request, not spend its own setup window behind it.
func TestPinInterruptsHungDial(t *testing.T) {
	s := service(t, storetest.Dir(t), Endpoints{Tools: idle})
	key, err := identity.Open(t.TempDir())
	check(t, err)
	check(t, key.TrustClient(t.Context(), s.key.Peer(), "core"))
	started, stopped := make(chan struct{}, 1), make(chan struct{}, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			started <- struct{}{}
			select {
			case <-r.Context().Done():
				stopped <- struct{}{}
			case <-ctx.Done():
			}
			return
		}
		servePin(ctx, w, r, key)
	}))
	defer srv.Close()
	defer cancel()
	base := "ws" + strings.TrimPrefix(srv.URL, "http")
	h := register(t, s, key.Peer().PublicKey, base+"/old")
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("saved-route dial didn't start")
	}
	check(t, s.RefreshRoute(ctx, h, base+"/new"))
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("saved-route dial not canceled")
	}
}
