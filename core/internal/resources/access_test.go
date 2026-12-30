package resources

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Revoke and regrant while the request is inside TLS establishment. The
// old operation must not borrow the new grant or send anything to /call.
func TestResourceGrantDuringConnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s := registry(t)
	var block atomic.Bool
	var calls atomic.Int32
	entered := make(chan struct{})
	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tools" {
			io.WriteString(w, tools)
			return
		}
		calls.Add(1)
		io.WriteString(w, `{"exit_code":0}`)
	}))
	srv.TLS = &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		if block.Swap(false) {
			close(entered)
			select {
			case <-resume:
			case <-ctx.Done():
			}
		}
		return nil, nil
	}}
	srv.StartTLS()
	defer srv.Close()
	defer release()
	s.roots = x509.NewCertPool()
	s.roots.AddCert(srv.Certificate())
	owner := s.owner
	view, err := owner.Register(ctx, "reg", Spec{Name: "service", Endpoint: Endpoint{URL: srv.URL}}, "", nil)
	require(t, err, nil)
	require(t, owner.SetMember(ctx, s.job.Member, view.ID, true), nil)
	block.Store(true)
	done := make(chan error, 1)
	go func() {
		_, e := invoke(ctx, s.child, view, Input{Tool: "info"})
		done <- e
	}()
	select {
	case <-entered:
	case e := <-done:
		t.Fatal(e)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	require(t, owner.SetMember(ctx, s.job.Member, view.ID, false), nil)
	require(t, owner.SetMember(ctx, s.job.Member, view.ID, true), nil)
	release()
	require(t, <-done, ErrMissing)
	if calls.Load() != 0 {
		t.Fatal("revoked call reached the server")
	}
	_, err = invoke(ctx, s.child, view, Input{Tool: "info"})
	require(t, err, nil)
	if calls.Load() != 1 {
		t.Fatal("new grant not usable")
	}
}

// A stuck server cannot block another registration. A retry resolves the
// latest credential without changing the identity of the revoked grant.
func TestResourceIndependentDelivery(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s := registry(t)
	slow := make(chan struct{}, 1)
	release := make(chan struct{})
	attempts := make(chan string, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow/revoke":
			slow <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		case "/fast/revoke":
			attempts <- r.Header.Get("Authorization")
			if r.Header.Get("Authorization") != "Bearer rotated" {
				w.WriteHeader(401)
			}
		default:
			io.WriteString(w, tools)
		}
	}))
	defer server.Close()
	defer close(release)
	done := make(chan struct{})
	go func() { defer close(done); s.ServeRevocations(ctx) }()
	defer func() { cancel(); <-done }()
	owner := s.owner
	queue := func(name string) Resource {
		t.Helper()
		v, err := owner.Register(ctx, name, Spec{Name: name, Endpoint: Endpoint{URL: server.URL + "/" + name}}, "original", nil)
		require(t, err, nil)
		require(t, owner.SetMember(ctx, s.job.Member, v.ID, true), nil)
		require(t, owner.SetMember(ctx, s.job.Member, v.ID, false), nil)
		return v
	}
	queue("slow")
	select {
	case <-slow:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	fast := queue("fast")
	select {
	case auth := <-attempts:
		if auth != "Bearer original" {
			t.Fatal("wrong credential")
		}
	case <-ctx.Done():
		t.Fatal("blocked by another server")
	}
	_, err := owner.Update(ctx, fast.Ref, Edits{BearerToken: new("rotated")})
	require(t, err, nil)
	select {
	case auth := <-attempts:
		if auth != "Bearer rotated" {
			t.Fatal("retried with stale credential")
		}
	case <-ctx.Done():
		t.Fatal("no retry")
	}
}
