package resources

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestResourcePublicDestinations(t *testing.T) {
	for _, raw := range []string{
		"http://example.org", "http://127.0.0.1", "https://localhost", "https://host.local",
		"https://service", "https://user@example.org", "https://example.org?a=b", "https://example.org/#frag",
	} {
		if (Endpoint{URL: raw}).external() {
			t.Fatal("accepted non-external URL", raw)
		}
	}
	guard := externalDialer().ControlContext
	for _, host := range []string{
		"0.0.0.0", "127.0.0.1", "10.1.2.3", "100.64.1.2", "169.254.169.254", "172.20.1.1", "192.168.10.1", "192.0.2.1", "198.18.0.1",
		"224.0.0.1", "240.0.0.1", "::1", "::ffff:127.0.0.1", "fc00::a", "fe80::10", "64:ff9b::a00:1", "2001:db8::1", "2002:7f00:1::",
	} {
		target := net.JoinHostPort(host, "443")
		if (Endpoint{URL: "https://" + target}).external() {
			t.Fatal("accepted literal", host)
		}
		require(t, guard(t.Context(), "tcp", target, nil), ErrDenied)
	}
	for _, host := range []string{"1.1.1.1", "2606:4700:4700::1111"} {
		target := net.JoinHostPort(host, "443")
		require(t, guard(t.Context(), "tcp", target, nil), nil)
	}
	// Exercise the real pre-connect check independently of URL validation.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require(t, err, nil)
	defer listener.Close()
	conn, err := externalDialer().DialContext(t.Context(), "tcp", listener.Addr().String())
	if conn != nil {
		conn.Close()
	}
	if !errors.Is(err, ErrDenied) {
		t.Fatal("connected to private destination", err)
	}
}

func TestResourceManagerHTTPS(t *testing.T) {
	ctx := t.Context()
	s := registry(t)
	mgr, member := s.manager, s.member
	var dispatched, revocations atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer private-1" && r.Header.Get("Authorization") != "Bearer private-2" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/tools", "/v2/tools":
			io.WriteString(w, tools)
		case "/api/call":
			dispatched.Add(1)
			io.WriteString(w, `{"exit_code":0,"stdout":"OK"}`)
		case "/api/revoke":
			revocations.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	// Keep TLS, certificate verification and all HTTP handling. Route the
	// public test hostname to this fixture without relying on external DNS.
	s.roots = x509.NewCertPool()
	s.roots.AddCert(srv.Certificate())
	var connections atomic.Int32
	s.dialExternal = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "example.com:443" {
			return nil, ErrDenied
		}
		connections.Add(1)
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	spec := Spec{Name: "build", Endpoint: Endpoint{URL: "https://example.com/api"}}
	_, err := member.Register(ctx, "", spec, "", nil)
	require(t, err, ErrDenied)
	_, err = mgr.Register(ctx, "", spec, "", &Rights{})
	require(t, err, ErrDenied)
	v, err := mgr.Register(ctx, "", spec, "private-1", nil)
	require(t, err, nil)
	if v.Policy.ManagedBy != "manager" || !v.CanUse || !v.Policy.Manager.Delegate || v.Endpoint != spec.Endpoint || !v.HasBearerToken {
		t.Fatal("missing manager rights", v)
	}
	v, err = mgr.Update(ctx, v.Ref, Edits{Name: new("renamed"), Description: new("test server")})
	require(t, err, nil)
	_, err = mgr.Update(ctx, v.Ref, Edits{URL: new("https://127.0.0.1"), BearerToken: new("")})
	require(t, err, ErrDenied)
	_, err = mgr.Update(ctx, v.Ref, Edits{URL: new("https://example.com/v2")})
	require(t, err, ErrInvalid)
	if connections.Load() != 1 {
		t.Fatal("unexpected request during edit")
	}
	v, err = mgr.Refresh(ctx, v.Ref)
	require(t, err, nil)
	require(t, mgr.SetMember(ctx, s.job.Member, v.ID, true), nil)
	h, err := member.Lookup(ctx, "renamed")
	require(t, err, nil)
	if h.Endpoint.URL != "" || h.HasBearerToken || h.Policy != nil {
		t.Fatal("member saw registration settings")
	}
	out, err := member.Invoke(ctx, h.Ref, Input{Tool: "info"})
	require(t, err, nil)
	if string(out.Stdout) != "OK" || dispatched.Load() != 1 {
		t.Fatal(out)
	}
	require(t, mgr.SetMember(ctx, s.job.Member, v.ID, false), nil)
	notices, err := s.pending(ctx, 10)
	require(t, err, nil)
	if len(notices) != 1 {
		t.Fatal(notices)
	}
	s.deliver(ctx, notices[0].id, 0)
	if revocations.Load() != 1 || connections.Load() != 4 {
		t.Fatal("missing guarded request", connections.Load(), revocations.Load())
	}
	_, err = mgr.Update(ctx, v.Ref, Edits{BearerToken: new("wrong")})
	require(t, err, ErrAuth)
	next, err := mgr.Update(ctx, v.Ref, Edits{URL: new("https://example.com/v2"), BearerToken: new("private-2")})
	require(t, err, nil)
	if !strings.HasSuffix(next.Endpoint.URL, "/v2") || next.Revision != v.Revision+1 {
		t.Fatal(next)
	}
	_, err = s.owner.Update(ctx, next.Ref, Edits{BearerToken: new("private-1")})
	require(t, err, nil)
	hidden, err := mgr.Get(ctx, v.ID)
	require(t, err, nil)
	if hidden.Endpoint.URL != "" || hidden.HasBearerToken || hidden.Policy.ManagedBy != "human" {
		t.Fatal("human takeover", hidden)
	}
	require(t, mgr.Delete(ctx, v.Ref), ErrDenied)
	v, err = mgr.Register(ctx, "", spec, "private-2", nil)
	require(t, err, nil)
	require(t, mgr.Delete(ctx, v.Ref), nil)
}
