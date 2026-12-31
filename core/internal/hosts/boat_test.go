package hosts

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/transport"
	"github.com/coder/websocket"
)

func TestBoatRoutePin(t *testing.T) {
	ctx := t.Context()
	s := service(t, storetest.Dir(t), Endpoints{Tools: idle})
	host, err := identity.Open(t.TempDir())
	check(t, err)
	wrong, err := identity.Open(t.TempDir())
	check(t, err)
	for _, key := range []*identity.Identity{host, wrong} {
		check(t, key.TrustClient(ctx, s.key.Peer(), "core"))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := host
		switch r.URL.Query().Get("_generation") {
		case "1":
			w.WriteHeader(http.StatusGone)
			return
		case "2":
			key = wrong
		}
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
		session, err := transport.Server(ctx, conn, key, key.Peer().MachineID())
		if err == nil {
			session.Close()
		}
	}))
	defer srv.Close()
	base := "ws" + strings.TrimPrefix(srv.URL, "http")
	original := base + "/sandbox?port=7431&_generation=1"
	id := register(t, s, host.Peer().PublicKey, original)
	for _, candidate := range []string{base + "/other?port=7431&_generation=3", base + "/sandbox?port=7432&_generation=3", original + "&more=1", original + "&_generation=3", base + "/sandbox?port=7431"} {
		if err := s.RefreshBoat(ctx, id, candidate); !errors.Is(err, problem.Conflict) {
			t.Fatal("accepted a different route", err)
		}
	}
	if err := s.RefreshBoat(ctx, id, base+"/sandbox?port=7431&_generation=2"); err == nil {
		t.Fatal("accepted a different pin")
	}
	records, err := s.records(ctx)
	check(t, err)
	if records[id].endpoint != original {
		t.Fatal("replaced route without proof")
	}
	next := base + "/sandbox?port=7431&_generation=3"
	check(t, s.RefreshBoat(ctx, id, next))
	current, err := s.records(ctx)
	check(t, err)
	if current[id].endpoint != next || current[id].epoch == records[id].epoch {
		t.Fatal("did not persist the verified change")
	}
}
