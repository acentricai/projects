package hosts

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acentricai/projects/internal/link"
)

func TestDialRetryAfter(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "60")
		http.Error(w, "private-body", http.StatusTooManyRequests)
	}))
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/private-route?_generation="
	p := dialPace{turn: make(chan struct{}, 1)}
	d := p.forHost("first")
	now := time.Now()
	_, err := d.connect(t.Context(), url+"1")
	if !errors.Is(err, link.ErrOffline) || !errors.Is(err, handshakeStatus(429)) || strings.Contains(err.Error(), "private") || !strings.Contains(err.Error(), "429") {
		t.Fatal(err)
	}
	if d.retry.Before(now.Add(time.Minute)) {
		t.Fatal("ignored Retry-After")
	}
	// The same cooldown applies to a new route. Waiting is interruptible
	// and doesn't spend the global budget or lose the reason for the wait.
	d.demand()
	check(t, d.acquire(t.Context(), nil))
	ctx, cancel := context.WithTimeout(t.Context(), 2*dialSpacing)
	defer cancel()
	_, err = d.open(ctx, url+"2", "2")
	d.release()
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, handshakeStatus(429)) || calls.Load() != 1 {
		t.Fatal(err, calls.Load())
	}
	_, err = p.forHost("other").connect(t.Context(), url+"1")
	if !errors.Is(err, handshakeStatus(429)) || calls.Load() != 2 {
		t.Fatal(err, calls.Load())
	}
	date := now.UTC().Truncate(time.Second).Add(time.Minute)
	if !retryAt(now, date.Format(http.TimeFormat)).Equal(date) || !retryAt(now, "-1").IsZero() {
		t.Fatal("bad Retry-After parsing")
	}
}

func TestDialTurns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := dialPace{turn: make(chan struct{}, 1)}
		d := p.forHost("test")
		// With the pin check in progress an ordinary reconnect may not
		// spend a global slot, and cancellation must still retire it.
		check(t, d.acquire(t.Context(), nil))
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { _, err := d.connect(ctx, "invalid"); done <- err }()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) || !p.next.IsZero() {
			t.Fatal(err, p.next)
		}
		d.release()
		start := time.Now()
		for range 3 {
			check(t, p.wait(t.Context()))
		}
		if delay := time.Since(start); delay != 2*dialSpacing {
			t.Fatal(delay)
		}
	})
}

func TestDialRetryAfterBounds(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, value := range []string{"2147483647", "9999999999999999999999", now.AddDate(20, 0, 0).Format(http.TimeFormat)} {
		if delay := retryAt(now, value).Sub(now); delay != 2*time.Minute {
			t.Errorf("Retry-After %q: %v", value, delay)
		}
	}
}

func TestDialObsoleteCooldown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("_generation") == "1" {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/sandbox?_generation="
	p := dialPace{turn: make(chan struct{}, 1)}
	d := p.forHost("test")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err := d.connect(ctx, url+"1"); !errors.Is(err, handshakeStatus(503)) {
		t.Fatal(err)
	}
	check(t, d.acquire(ctx, nil))
	defer d.release()
	if _, err := d.open(ctx, url+"2", "2"); !errors.Is(err, handshakeStatus(502)) {
		t.Fatal(err)
	}
}

// A sleeping sandbox redirects the saved route. A second passive attempt
// must spend neither a request at the edge nor a place in the dial queue.
func TestSleepingRedirect(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Location", "/untrusted")
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/sandbox?_generation=1"
	p := dialPace{turn: make(chan struct{}, 1)}
	d := p.forHost("sleeping")
	_, err := d.connect(t.Context(), url)
	if !errors.Is(err, handshakeStatus(http.StatusFound)) {
		t.Fatal(err)
	}
	slot := p.next
	for range 5 {
		_, err = d.connect(t.Context(), url)
		if !errors.Is(err, link.ErrOffline) || calls.Load() != 1 || p.next != slot {
			t.Fatalf("passive reconnect consumed a slot: %d requests, %v", calls.Load(), err)
		}
	}
	d.demand()
	_, err = d.connect(t.Context(), url)
	if !errors.Is(err, handshakeStatus(http.StatusFound)) || calls.Load() != 2 {
		t.Fatal("wake was delayed by the passive backoff", err, calls.Load())
	}
	// A request does not disable the passive backoff forever.
	d.neededUntil = time.Now().Add(-time.Second)
	_, _ = d.connect(t.Context(), url)
	if calls.Load() != 2 {
		t.Fatal("kept retrying the sleeping route")
	}
	d.passiveAfter = time.Now().Add(-time.Second)
	_, _ = d.connect(t.Context(), url)
	if calls.Load() != 3 {
		t.Fatal("passive recovery never resumed")
	}
}
