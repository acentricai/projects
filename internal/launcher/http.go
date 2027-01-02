package launcher

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
)

// Handler serves a launcher on its socket.
func Handler(s Service) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/state", func(w http.ResponseWriter, r *http.Request) {
		after, err := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		if r.URL.Query().Has("after") && err != nil {
			fail(w, &Error{Invalid, "after is not a number"})
			return
		}
		state, err := s.State(r.Context(), after)
		answer(w, state, err)
	})
	post(mux, "start", func(ctx context.Context, _ struct{}) (any, error) { return nil, s.Start(ctx) })
	post(mux, "stop", func(ctx context.Context, _ struct{}) (any, error) { return nil, s.Stop(ctx) })
	post(mux, "open", func(ctx context.Context, _ struct{}) (any, error) {
		address, err := s.Open(ctx)
		return opened{address}, err
	})
	post(mux, "look", func(ctx context.Context, _ struct{}) (any, error) { return nil, s.Look(ctx) })
	post(mux, "update", func(ctx context.Context, q update) (any, error) { return nil, s.Update(ctx, q.Version) })
	post(mux, "return", func(ctx context.Context, _ struct{}) (any, error) { return nil, s.Return(ctx) })
	post(mux, "settings", func(ctx context.Context, q Settings) (any, error) { return nil, s.Set(ctx, q) })
	post(mux, "allow", func(ctx context.Context, q Core) (any, error) { return nil, s.Allow(ctx, q) })
	post(mux, "deny", func(ctx context.Context, q deny) (any, error) { return nil, s.Deny(ctx, q.PublicKey) })
	return mux
}

type (
	opened struct {
		Address string `json:"address"`
	}
	update struct {
		Version string `json:"version"`
	}
	deny struct {
		PublicKey ed25519.PublicKey `json:"public_key"`
	}
)

func post[T any](mux *http.ServeMux, name string, call func(context.Context, T) (any, error)) {
	mux.HandleFunc("POST /v1/"+name, func(w http.ResponseWriter, r *http.Request) {
		var q T
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&q); err != nil {
			fail(w, &Error{Invalid, "the request is not valid JSON"})
			return
		}
		reply, err := call(r.Context(), q)
		answer(w, reply, err)
	})
}

func answer(w http.ResponseWriter, reply any, err error) {
	if err != nil {
		fail(w, err)
		return
	}
	if reply == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(reply)
}

func fail(w http.ResponseWriter, err error) {
	var e *Error
	if !errors.As(err, &e) {
		slog.Error("launcher request", "error", err)
		e = &Error{Unavailable, "Something went wrong. The launcher's log says more."}
	}
	status := map[Code]int{Invalid: http.StatusBadRequest, Conflict: http.StatusConflict}[e.Code]
	if status == 0 {
		status = http.StatusServiceUnavailable
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(e)
}

// Client talks to the launcher of this computer.
type Client struct{ http http.Client }

var _ Service = (*Client)(nil)

// Dial does not connect yet. A missing launcher is an error of the first call.
func Dial(socket string) *Client {
	return &Client{http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", socket)
	}}}}
}

func (c *Client) do(ctx context.Context, method, path string, body, reply any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	r, err := http.NewRequestWithContext(ctx, method, "http://launcher/v1/"+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	resp, err := c.http.Do(r)
	if err != nil {
		return fmt.Errorf("the launcher does not answer: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		e := new(Error)
		if err := json.NewDecoder(resp.Body).Decode(e); err != nil || e.Code == "" {
			return fmt.Errorf("the launcher answered %s", resp.Status)
		}
		return e
	}
	if reply == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(reply)
}

func (c *Client) post(ctx context.Context, name string, body any) error {
	return c.do(ctx, "POST", name, body, nil)
}

func (c *Client) State(ctx context.Context, revision int64) (State, error) {
	var s State
	err := c.do(ctx, "GET", "state?after="+strconv.FormatInt(revision, 10), struct{}{}, &s)
	return s, err
}

func (c *Client) Open(ctx context.Context) (string, error) {
	var reply opened
	err := c.do(ctx, "POST", "open", struct{}{}, &reply)
	return reply.Address, err
}

func (c *Client) Start(ctx context.Context) error  { return c.post(ctx, "start", struct{}{}) }
func (c *Client) Stop(ctx context.Context) error   { return c.post(ctx, "stop", struct{}{}) }
func (c *Client) Look(ctx context.Context) error   { return c.post(ctx, "look", struct{}{}) }
func (c *Client) Return(ctx context.Context) error { return c.post(ctx, "return", struct{}{}) }

func (c *Client) Update(ctx context.Context, version string) error {
	return c.post(ctx, "update", update{version})
}

func (c *Client) Set(ctx context.Context, s Settings) error { return c.post(ctx, "settings", s) }
func (c *Client) Allow(ctx context.Context, core Core) error {
	return c.post(ctx, "allow", core)
}

func (c *Client) Deny(ctx context.Context, key ed25519.PublicKey) error {
	return c.post(ctx, "deny", deny{key})
}
