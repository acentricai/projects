package server

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/acentricai/projects/gateway/internal/state"
)

type countingListener struct {
	net.Listener
	accepts atomic.Int64
}

func (l *countingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.accepts.Add(1)
	}
	return c, err
}

func BenchmarkProxyBurst(b *testing.B) {
	dir, err := os.MkdirTemp("", "gwbench")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { os.RemoveAll(dir) })
	st, err := state.Open(dir)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { st.Close() })

	sock := filepath.Join(dir, "client.sock")
	rawLn, err := net.Listen("unix", sock)
	if err != nil {
		b.Fatal(err)
	}
	ln := &countingListener{Listener: rawLn}
	coreSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	coreSrv.Listener = ln
	coreSrv.Start()
	b.Cleanup(coreSrv.Close)

	s, err := build(Config{Origin: origin, Core: sock, DB: st.DB}, testRoutes)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = s.Close() })
	key, err := s.devices.NewKey("")
	if err != nil {
		b.Fatal(err)
	}
	_, token, err := s.devices.Pair(key.Key, "Laptop")
	if err != nil {
		b.Fatal(err)
	}
	cookie := &http.Cookie{Name: s.cookieName(), Value: token}

	// Simulate repeated bursts of 16 parallel browser requests (e.g. startup/navigation across tabs).
	const burst = 16
	b.ResetTimer()
	startAccepts := ln.accepts.Load()
	for b.Loop() {
		var wg sync.WaitGroup
		wg.Add(burst)
		for range burst {
			go func() {
				defer wg.Done()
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
			}()
		}
		wg.Wait()
	}
	dials := ln.accepts.Load() - startAccepts
	b.ReportMetric(float64(dials)/float64(b.N), "dials/burst")
}

func BenchmarkProxyConcurrentBurst(b *testing.B) {
	dir, err := os.MkdirTemp("", "gwbenchc")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { os.RemoveAll(dir) })
	st, err := state.Open(dir)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { st.Close() })

	const burst = 16
	var arrived atomic.Int32
	gate := make(chan struct{})
	var gateMu sync.Mutex

	sock := filepath.Join(dir, "client.sock")
	rawLn, err := net.Listen("unix", sock)
	if err != nil {
		b.Fatal(err)
	}
	ln := &countingListener{Listener: rawLn}
	coreSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gateMu.Lock()
		g := gate
		if arrived.Add(1) == burst {
			arrived.Store(0)
			gate = make(chan struct{})
			close(g)
		}
		gateMu.Unlock()
		<-g
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	coreSrv.Listener = ln
	coreSrv.Start()
	b.Cleanup(coreSrv.Close)

	s, err := build(Config{Origin: origin, Core: sock, DB: st.DB}, testRoutes)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = s.Close() })
	key, err := s.devices.NewKey("")
	if err != nil {
		b.Fatal(err)
	}
	_, token, err := s.devices.Pair(key.Key, "Laptop")
	if err != nil {
		b.Fatal(err)
	}
	cookie := &http.Cookie{Name: s.cookieName(), Value: token}

	// Warm up one burst so initial dials are outside the measured loop.
	runBurst := func() {
		var wg sync.WaitGroup
		wg.Add(burst)
		for range burst {
			go func() {
				defer wg.Done()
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
			}()
		}
		wg.Wait()
	}
	runBurst()

	b.ResetTimer()
	startAccepts := ln.accepts.Load()
	for b.Loop() {
		runBurst()
	}
	dials := ln.accepts.Load() - startAccepts
	b.ReportMetric(float64(dials)/float64(b.N), "dials/burst")
}
