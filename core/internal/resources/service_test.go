package resources

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestResourceConcurrentChanges(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	s := registry(t)
	started := make(chan struct{}, 5)
	release := make(chan struct{})
	var count atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if count.Add(1) > 1 {
			io.Copy(io.Discard, r.Body)
			started <- struct{}{}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		if r.URL.Path == "/tools" {
			io.WriteString(w, tools)
		} else {
			io.WriteString(w, `{"exit_code":0}`)
		}
	}))
	defer server.Close()
	defer cancel()
	spec := Spec{Name: "parallel", Endpoint: Endpoint{URL: server.URL}}
	r, err := s.owner.Register(ctx, "reg", spec, "", &Rights{Use: true})
	require(t, err, nil)
	require(t, s.owner.SetMember(t.Context(), s.job.Member, r.ID, true), nil)
	calls := make(chan error, 2)
	for _, a := range []Access{s.member, s.manager} {
		go func() { _, e := invoke(ctx, a, r, Input{Tool: "info"}); calls <- e }()
	}
	refresh := make(chan error, 1)
	go func() { _, e := s.owner.Refresh(ctx, r.Ref); refresh <- e }()
	for range 3 {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("calls serialized or stalled")
		}
	}
	spec.Name = "edited"
	newer, err := s.owner.Update(ctx, r.Ref, Edits{Name: &spec.Name})
	require(t, err, nil)
	close(release)
	require(t, <-refresh, ErrConflict)
	for range 2 {
		require(t, <-calls, nil)
	}
	if count.Load() != 4 {
		t.Fatal("request replayed")
	}
	got, err := s.owner.Get(ctx, r.ID)
	require(t, err, nil)
	if !reflect.DeepEqual(got, newer) {
		t.Fatal("stale refresh overwrote edit")
	}
}

func TestResourceProtocolErrors(t *testing.T) {
	ctx := t.Context()
	s := registry(t)
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); io.WriteString(w, tools) }))
	defer target.Close()
	var status atomic.Int32
	status.Store(200)
	var body atomic.Value
	body.Store(tools)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Location", target.URL)
		w.WriteHeader(int(status.Load()))
		io.WriteString(w, body.Load().(string))
	}))
	defer server.Close()
	spec := Spec{Name: "private", Endpoint: Endpoint{URL: server.URL}}
	r, err := s.owner.Register(ctx, "reg", spec, "private-token", &Rights{Use: true})
	require(t, err, nil)
	require(t, s.owner.SetMember(t.Context(), s.job.Member, r.ID, true), nil)
	moved := Spec{Name: "private", Endpoint: Endpoint{URL: target.URL}}
	_, err = s.owner.Update(ctx, r.Ref, Edits{URL: &moved.Endpoint.URL})
	require(t, err, ErrInvalid)
	status.Store(307)
	_, err = s.owner.Refresh(ctx, r.Ref)
	require(t, err, ErrUnavailable)
	_, err = invoke(ctx, s.manager, r, Input{Tool: "info"})
	require(t, err, ErrUnavailable)
	require(t, s.owner.SetMember(ctx, s.job.Member, r.ID, false), nil)
	notices, err := s.pending(ctx, 1)
	require(t, err, nil)
	require(t, s.sendNotice(ctx, notices[0].id), ErrUnavailable)
	if calls.Load() != 4 || hits.Load() != 0 {
		t.Fatal("followed redirect or migrated token")
	}
	status.Store(200)
	body.Store(`{"tools":[{"name":"probe","summary":"Bearer private-token"}]}`)
	_, err = s.owner.Refresh(ctx, r.Ref)
	require(t, err, ErrResponse)
	for _, v := range []string{`{"exit_code":0,"stdout":"private-token"}`, `{"exit_code":1,"stderr_base64":"cHJpdmF0ZS10b2tlbg=="}`, `{}`, `{"exit_code":null}`, `{"exit_code":-1}`, `{"exit_code":256}`, `{"exit_code":1,"stdout":"oops","stdout_base64":"AAAA"}`, `{"exit_code":0,"stderr_base64":"!!"}`, `{"exit_code":0}{}`, `{"exit_code":0,"stdout":"` + strings.Repeat("a", maxData) + `","stderr":"a"}`} {
		body.Store(v)
		_, err = invoke(ctx, s.manager, r, Input{Tool: "info"})
		require(t, err, ErrResponse)
	}
	for _, v := range []string{"file:///tmp", "http://192.0.2.1", "http://localhost", "https://bad:0", "https://user:pass@host", "https://host?token=a", "https://host#x", "https://:8080", "https://bad:65536", ""} {
		if (Endpoint{URL: v}).valid() {
			t.Fatal("accepted", v)
		}
	}
	for _, secret := range []string{"a\nb", "b c", "Bearer example", "a=b", strings.Repeat("x", 8193)} {
		_, err = s.owner.Register(ctx, "bad", moved, secret, nil)
		require(t, err, ErrInvalid)
	}
	if hits.Load() != 0 {
		t.Fatal("invalid input made request")
	}
	spec.Endpoint = moved.Endpoint
	after, err := s.owner.Update(ctx, r.Ref, Edits{URL: &spec.Endpoint.URL, BearerToken: new("")})
	require(t, err, nil)
	if hits.Load() != 1 || after.HasBearerToken {
		t.Fatal("endpoint not moved")
	}
}

func TestResourceLostReply(t *testing.T) {
	s := registry(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tools" {
			fmt.Fprint(w, tools)
			return
		}
		calls.Add(1)
		c, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		c.Close()
	}))
	defer server.Close()
	r, err := s.owner.Register(t.Context(), "reg", Spec{Name: "once", Endpoint: Endpoint{URL: server.URL}}, "", nil)
	require(t, err, nil)
	require(t, s.owner.SetMember(t.Context(), s.job.Member, r.ID, true), nil)
	_, err = s.owner.Call(t.Context(), "key", r.ID, Input{Tool: "info"})
	require(t, err, ErrUnavailable)
	_, err = s.owner.Call(t.Context(), "key", r.ID, Input{Tool: "info"})
	require(t, err, ErrUnknown)
	if calls.Load() != 1 {
		t.Fatal("replayed side effect after disconnect")
	}
}

func TestResourceCancellation(t *testing.T) {
	s := registry(t)
	started := make(chan struct{})
	ended := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tools" {
			io.WriteString(w, tools)
			return
		}
		io.Copy(io.Discard, r.Body)
		close(started)
		select {
		case <-r.Context().Done():
			close(ended)
		case <-time.After(5 * time.Second):
			t.Error("server did not observe lost client")
		}
	}))
	defer server.Close()
	r, err := s.owner.Register(t.Context(), "reg", Spec{Name: "cancel", Endpoint: Endpoint{URL: server.URL}}, "", nil)
	require(t, err, nil)
	require(t, s.owner.SetMember(t.Context(), s.job.Member, r.ID, true), nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	finished := make(chan error, 1)
	go func() { _, err := invoke(ctx, s.member, r, Input{Tool: "info"}); finished <- err }()
	select {
	case <-started:
		cancel()
	case <-ctx.Done():
		t.Fatal("call did not arrive")
	}
	require(t, <-finished, context.Canceled)
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("transport stayed open")
	}
}
