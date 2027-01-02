package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/acentricai/projects/core/internal/gateway"
	"github.com/acentricai/projects/core/internal/store/storetest"
)

const burst = 16

// benchBursts sends parallel requests of one browser, as when the client starts.
func benchBursts(b *testing.B, routes http.HandlerFunc) {
	s, err := build(Config{Origin: origin, Routes: routes, DB: storetest.Open(b, gateway.Schema)}, testRoutes)
	if err != nil {
		b.Fatal(err)
	}
	key, err := s.devices.NewKey("")
	if err != nil {
		b.Fatal(err)
	}
	_, token, err := s.devices.Pair(key.Key, "Laptop")
	if err != nil {
		b.Fatal(err)
	}
	cookie := &http.Cookie{Name: s.cookieName(), Value: token}
	for b.Loop() {
		var wg sync.WaitGroup
		for range burst {
			wg.Go(func() {
				w := httptest.NewRecorder()
				r := httptest.NewRequest("GET", "/v1/open/1", nil)
				r.Host = s.origin.Host
				r.Header.Set("Origin", s.origin.String())
				r.AddCookie(cookie)
				s.ServeHTTP(w, r)
				if w.Code != http.StatusOK {
					b.Errorf("status = %d", w.Code)
				}
				_, _ = io.Copy(io.Discard, w.Body)
			})
		}
		wg.Wait()
	}
}

func ok(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func BenchmarkProxyBurst(b *testing.B) {
	benchBursts(b, func(w http.ResponseWriter, r *http.Request) { ok(w) })
}

// All requests of a burst are in Core at the same time.
func BenchmarkProxyConcurrentBurst(b *testing.B) {
	var arrived atomic.Int32
	gate := make(chan struct{})
	var mu sync.Mutex
	benchBursts(b, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		g := gate
		if arrived.Add(1) == burst {
			arrived.Store(0)
			gate = make(chan struct{})
			close(g)
		}
		mu.Unlock()
		<-g
		ok(w)
	})
}
