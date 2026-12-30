package boat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acentricai/projects/internal/link"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fakeBoat(t *testing.T, serve http.HandlerFunc) *Client {
	t.Helper()
	s := httptest.NewServer(serve)
	t.Cleanup(s.Close)
	b := New("secret-key")
	b.base = s.URL + "/sandboxes"
	return b
}

func TestBoatLostReply(t *testing.T) {
	var creates, lookups atomic.Int32
	first := make(chan []byte, 1)
	b := fakeBoat(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-key" {
			t.Error("missing key")
		}
		switch {
		case r.Method == "POST" && r.URL.Path == "/sandboxes":
			body, _ := io.ReadAll(r.Body)
			if r.Header.Get("Idempotency-Key") != "my-token" || bytes.Contains(body, []byte("secret-key")) {
				t.Error("unsafe create")
			}
			var input struct {
				NoEnv      bool
				Type       string
				TTLSeconds int
				Labels     map[string]string
			}
			if json.Unmarshal(body, &input) != nil || !input.NoEnv || input.Type != "large" || input.TTLSeconds != 900 || input.Labels[ownershipLabel] != "my-token" {
				t.Error("bad creation options")
			}
			if creates.Add(1) == 1 {
				first <- body
				w.WriteHeader(502)
				fmt.Fprint(w, "gateway lost the reply")
				return
			}
			select {
			case previous := <-first:
				if !bytes.Equal(previous, body) {
					t.Error("retry changed request")
				}
			default:
				t.Error("extra creation")
			}
			fmt.Fprint(w, `{"ok":true,"sandbox":{"id":"bx_one"}}`)
		case r.Method == "GET" && r.URL.Query().Get("label") == "core-machine=my-token":
			lookups.Add(1)
			fmt.Fprint(w, `{"ok":true,"sandboxes":[{"id":"bx_one","labels":{"core-machine":"my-token"}}]}`)
		default:
			t.Error("unexpected Boat operation")
			w.WriteHeader(400)
		}
	})
	start := time.Now()
	o := Options{Size: "large"}
	if _, err := b.Allocate(t.Context(), "my-token", o, start); !errors.Is(err, link.ErrUnavailable) {
		t.Fatal(err)
	}
	for _, when := range []time.Time{start, start.Add(-25 * time.Hour)} {
		id, err := b.Allocate(t.Context(), "my-token", o, when)
		check(t, err)
		if id != "bx_one" {
			t.Fatal("lost allocation")
		}
	}
	if creates.Load() != 2 || lookups.Load() != 1 {
		t.Fatal("unsafe late create")
	}
}

func TestBoatOwnership(t *testing.T) {
	var deletes atomic.Int32
	b := fakeBoat(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /sandboxes/bx_one":
			fmt.Fprint(w, `{"ok":true,"sandbox":{"id":"bx_one","labels":{"core-machine":"right"}}}`)
		case "GET /sandboxes":
			fmt.Fprint(w, `{"ok":true,"sandboxes":[{"id":"bx_one","labels":{"core-machine":"right"}}]}`)
		case "DELETE /sandboxes/bx_one":
			if r.Header.Get("X-Ascii-Confirm-Delete") != "bx_one" {
				t.Error("missing confirmation")
			}
			deletes.Add(1)
			fmt.Fprint(w, `{"ok":true}`)
		default:
			t.Error("unexpected operation")
			w.WriteHeader(400)
		}
	})
	if _, _, err := b.Installer(t.Context(), "bx_one", "wrong"); !errors.Is(err, link.ErrConflict) {
		t.Fatal(err)
	}
	if err := b.Delete(t.Context(), "bx_one", "wrong", time.Now()); !errors.Is(err, link.ErrConflict) {
		t.Fatal(err)
	}
	if deletes.Load() != 0 {
		t.Fatal("deleted a foreign environment")
	}
	check(t, b.Delete(t.Context(), "", "right", time.Now()))
	if deletes.Load() != 1 {
		t.Fatal("did not clean up allocation with a lost response")
	}
}

func TestBoatChannel(t *testing.T) {
	b := fakeBoat(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sandboxes/bx_one":
			fmt.Fprint(w, `{"ok":true,"sandbox":{"id":"bx_one","labels":{"core-machine":"token"}}}`)
		case "/sandboxes/bx_one/host":
			fmt.Fprint(w, `{"ok":true,"url":"https://private.example/hidden"}`)
		case "/sandboxes/bx_one/commands":
			var cmd struct{ Command, Stdin string }
			if json.NewDecoder(r.Body).Decode(&cmd) != nil || !strings.HasPrefix(cmd.Command, "base64 -d |") || cmd.Stdin != "AP8=" || strings.Contains(cmd.Command, "secret-key") {
				t.Error("bad channel")
			}
			fmt.Fprint(w, `{"ok":true,"exitCode":0,"stdout":"passed"}`)
		default:
			t.Error("unexpected operation")
			w.WriteHeader(400)
		}
	})
	endpoint, run, err := b.Installer(t.Context(), "bx_one", "token")
	check(t, err)

	if endpoint != "wss://private.example/hidden" {
		t.Fatal("incorrect route")
	}
	data, err := run(t.Context(), "cat", []byte{0, 255})
	check(t, err)
	if string(data) != "passed" {
		t.Fatal("lost output")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := run(ctx, "cat", nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestBoatPower(t *testing.T) {
	var resumes, updates atomic.Int32
	var expired atomic.Bool
	b := fakeBoat(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			TTLSeconds int
			NoEnv      bool
		}
		if r.Method != "GET" && json.NewDecoder(r.Body).Decode(&in) != nil {
			t.Error("missing options")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /sandboxes/bx_one":
			state, expiredAt := "archived", ""
			if resumes.Load() > 0 {
				state = "running"
			}
			if expired.Load() {
				state, expiredAt = "archived", "2026-01-05T00:00:00Z"
			}
			fmt.Fprintf(w, `{"ok":true,"sandbox":{"id":"bx_one","labels":{"core-machine":"owned"},"state":%q,"dataExpiresAt":"2026-01-05T00:00:00Z","dataExpiredAt":%q}}`, state, expiredAt)
			return
		case "POST /sandboxes/bx_one/resume":
			if resumes.Add(1) != 1 || !in.NoEnv || in.TTLSeconds != boatLeaseSeconds {
				t.Error("bad resume")
			}
		case "PATCH /sandboxes/bx_one":
			expect := boatLeaseSeconds
			if updates.Add(1) == 2 {
				expect = 7
			}
			if in.TTLSeconds != expect {
				t.Error("unexpected TTL")
			}
		default:
			t.Error("unexpected provider request", r.Method, r.URL.Path)
		}
		fmt.Fprint(w, `{"ok":true}`)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	status, err := b.Inspect(ctx, "bx_one", "owned")
	check(t, err)
	if status.State != "asleep" || status.ExpiresAt != "2026-01-05T00:00:00Z" {
		t.Fatal(status)
	}
	check(t, b.Maintain(ctx, "bx_one", "owned", false, 7))
	if err = b.Maintain(ctx, "bx_one", "other", true, 7); !errors.Is(err, link.ErrConflict) {
		t.Fatal("ownership mismatch")
	}
	if resumes.Load() != 0 || updates.Load() != 0 {
		t.Fatal("passive read affected power")
	}
	check(t, b.Maintain(ctx, "bx_one", "owned", true, 7))
	check(t, b.Maintain(ctx, "bx_one", "owned", false, 7))
	expired.Store(true)
	if err = b.Maintain(ctx, "bx_one", "owned", true, 7); !errors.Is(err, link.ErrUnavailable) {
		t.Fatal("expired sandbox accepted")
	}
	if resumes.Load() != 1 || updates.Load() != 2 {
		t.Fatal("unexpected power transitions")
	}
}

func TestBoatAccountValidation(t *testing.T) {
	b := fakeBoat(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("unexpected billable action")
		}
		switch r.URL.Path {
		case "/me":
			if r.Header.Get("Authorization") != "Bearer boat_good" {
				w.WriteHeader(401)
				fmt.Fprint(w, `{"ok":false}`)
				return
			}
			fmt.Fprint(w, `{"ok":true,"user":{"email":"user@example.test"}}`)
		case "/sandboxes":
			if r.Header.Get("Authorization") != "Bearer boat_good" {
				t.Error("live key missing")
			}
			fmt.Fprint(w, `{"ok":true}`)
		default:
			t.Error("wrong Boat path")
		}
	})
	if _, err := b.Verify(t.Context(), "boat_bad"); !errors.Is(err, link.ErrDenied) {
		t.Fatal(err)
	}
	name, err := b.Verify(t.Context(), "boat_good")
	check(t, err)
	if name != "user@example.test" || b.key != "secret-key" {
		t.Fatal("unexpected validation side effect")
	}
	b.SetKey("boat_good")
	check(t, b.call(t.Context(), "GET", "", nil, nil))
}

func TestUnknownAllocation(t *testing.T) {
	ctx := t.Context()
	b := fakeBoat(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("mutated a sandbox without an ID")
		}
		fmt.Fprint(w, `{"ok":true,"sandboxes":[]}`)
	})
	if _, err := b.Allocate(ctx, "label", Options{}, time.Now().Add(-23*time.Hour)); !errors.Is(err, link.ErrConflict) {
		t.Fatal(err)
	}
	if err := b.Delete(ctx, "", "label", time.Now()); !errors.Is(err, link.ErrUnavailable) {
		t.Fatal(err)
	}
	check(t, b.Delete(ctx, "", "label", time.Now().Add(-2*time.Minute)))
}

func TestNoRedirectOrErrorBody(t *testing.T) {
	b := fakeBoat(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/me" {
			t.Error("followed redirect")
		}
		w.Header().Set("Location", "/target")
		w.WriteHeader(307)
		fmt.Fprint(w, "provider body")
	})
	if _, err := b.Verify(t.Context(), "boat_test"); !errors.Is(err, link.ErrUnavailable) || strings.Contains(err.Error(), "provider body") {
		t.Fatal("unexpected provider error")
	}
}

func TestRestartRequests(t *testing.T) {
	var stopped atomic.Bool
	b := fakeBoat(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /sandboxes/bx?include=dataExpiresAt":
			state := "running"
			if stopped.Load() {
				state = "archived"
			}
			fmt.Fprintf(w, `{"ok":true,"sandbox":{"id":"bx","labels":{"core-machine":"owned"},"state":%q,"stop":{"id":"stop_id","status":"completed"}}}`, state)
		case "POST /sandboxes/bx/stop":
			var input map[string]any
			if json.NewDecoder(r.Body).Decode(&input) != nil || len(input) != 1 || input["requireDiskRetention"] != true {
				t.Error("unexpected stop options")
			}
			stopped.Store(true)
			fmt.Fprint(w, `{"ok":true,"id":"bx","status":"archiving","operation":{"id":"stop_id","status":"pending"}}`)
		case "POST /sandboxes/bx/resume?include=freshMachine":
			var input struct {
				FreshMachine, NoEnv bool
				TTLSeconds          int
			}
			if json.NewDecoder(r.Body).Decode(&input) != nil || !input.FreshMachine || !input.NoEnv || input.TTLSeconds != IdleSeconds {
				t.Error("not a fresh, bounded resume")
			}
			fmt.Fprint(w, `{"ok":true,"id":"bx","freshMachine":true}`)
		default:
			t.Error(r.URL)
		}
	})
	ctx := t.Context()
	if _, err := b.Stop(ctx, "bx", "wrong"); !errors.Is(err, link.ErrConflict) || stopped.Load() {
		t.Fatal("wrong owner", err)
	}
	if _, err := b.FreshResume(ctx, "bx", "owned"); !errors.Is(err, link.ErrConflict) {
		t.Fatal("not saved yet", err)
	}
	op, err := b.Stop(ctx, "bx", "owned")
	check(t, err)
	st, err := b.Inspect(ctx, "bx", "owned")
	check(t, err)
	if op.Status != "pending" || st.Stop.ID != op.ID || st.Stop.Status != "completed" {
		t.Fatal(st)
	}
	fresh, err := b.FreshResume(ctx, "bx", "owned")
	check(t, err)
	if !fresh {
		t.Fatal("memory restoration not disabled")
	}
}
