package boat

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/places/placestest"
)

func TestService(t *testing.T) {
	placestest.Run(t, func(t *testing.T) placestest.Setup {
		a := &boatAPI{boxes: make(map[string]*box)}
		b := fakeBoat(t, a.serve)
		b.SetKey("boat_test")
		b.Deploy = a
		return placestest.Setup{
			Service:    b,
			Count:      func() int { a.mu.Lock(); defer a.mu.Unlock(); return len(a.boxes) },
			Running:    func(id string) string { a.mu.Lock(); defer a.mu.Unlock(); return a.boxes[id].version },
			Sleep:      func(id string) { a.mu.Lock(); defer a.mu.Unlock(); a.boxes[id].State = "archived" },
			Lose:       func() { a.mu.Lock(); defer a.mu.Unlock(); a.lose = true },
			Refuse:     func() { b.SetKey("boat_rejected") },
			RejectStop: func() { a.mu.Lock(); defer a.mu.Unlock(); a.rejectStop = true },
			LoseResume: func() { a.mu.Lock(); defer a.mu.Unlock(); a.loseResume = true },
		}
	})
}

type box struct {
	sandbox
	State   string
	Stop    stopOperation
	key     ed25519.PublicKey
	version string
}

type boatAPI struct {
	mu                           sync.Mutex
	boxes                        map[string]*box
	lose, rejectStop, loseResume bool
}

func (a *boatAPI) serve(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer boat_test" {
		w.WriteHeader(401)
		return
	}
	reply := map[string]any{"ok": true}
	switch r.Method + " " + r.URL.Path {
	case "GET /me":
		reply["user"] = map[string]string{"login": "test"}
	case "POST /sandboxes":
		var input sandbox
		if json.NewDecoder(r.Body).Decode(&input) != nil || r.Header.Get("Idempotency-Key") != input.Labels[ownershipLabel] {
			w.WriteHeader(400)
			return
		}
		id := "bx_" + r.Header.Get("Idempotency-Key")
		if a.boxes[id] == nil {
			input.ID = id
			key, _, _ := ed25519.GenerateKey(nil)
			a.boxes[id] = &box{sandbox: input, State: "running", key: key}
		}
		if a.lose {
			a.lose = false
			w.WriteHeader(502)
			return
		}
		reply["sandbox"] = a.boxes[id]
	case "GET /sandboxes":
		boxes := []*box{}
		for _, b := range a.boxes {
			if r.URL.Query().Get("label") == ownershipLabel+"="+b.Labels[ownershipLabel] {
				boxes = append(boxes, b)
			}
		}
		reply["sandboxes"] = boxes
	default:
		id, action, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/sandboxes/"), "/")
		b := a.boxes[id]
		if b == nil {
			w.WriteHeader(404)
			fmt.Fprint(w, `{"ok":false}`)
			return
		}
		switch r.Method + " /" + action {
		case "GET /":
			reply["sandbox"] = b
		case "PATCH /":
		case "DELETE /":
			delete(a.boxes, id)
		case "POST /host":
			reply["url"] = "https://" + id + ".example.test/"
		case "POST /commands":
			reply["exitCode"], reply["stdout"] = 0, id
		case "POST /stop":
			b.Stop = stopOperation{ID: "stop_id", Status: "completed"}
			if a.rejectStop {
				a.rejectStop = false
				b.Stop.Status = "failed"
			} else {
				b.State = "archived"
			}
			reply["id"], reply["operation"] = id, b.Stop
		case "POST /resume":
			b.State = "running"
			reply["id"], reply["freshMachine"] = id, !a.loseResume
			a.loseResume = false
		default:
			w.WriteHeader(400)
			return
		}
	}
	json.NewEncoder(w).Encode(reply)
}

// Stand in for the installer, but reach the target through the real command channel.
func (a *boatAPI) Deploy(ctx context.Context, run hosts.Run, s hosts.Spec, accept func(context.Context, hosts.Registration) error) error {
	if err := s.Validate(); err != nil {
		return err
	}
	id, err := run(ctx, "install", nil)
	if err != nil {
		return err
	}
	if s.Target != "boat:"+string(id) {
		return fmt.Errorf("wrong target")
	}
	a.mu.Lock()
	b := a.boxes[string(id)]
	old := b.version
	b.version = s.Version
	a.mu.Unlock()
	err = accept(ctx, hosts.Registration{PublicKey: b.key, Endpoint: s.Endpoint})
	if err != nil {
		a.mu.Lock()
		b.version = old
		a.mu.Unlock()
	}
	return err
}
