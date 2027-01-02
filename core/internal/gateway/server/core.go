package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/gateway/devices"
	"github.com/acentricai/projects/core/internal/gateway/previews"
)

// The other modules see only these headers of a browser. In particular no cookies,
// nothing from proxies and no client header that Gateway did not set.
var passed = []string{"Accept", "Content-Type", api.KeyHeader, "Last-Event-ID"}

// Only for a WebSocket.
var upgrading = []string{"Upgrade", "Sec-Websocket-Key", "Sec-Websocket-Version", "Sec-Websocket-Protocol", "Sec-Websocket-Extensions"}

// core calls the routes of the other modules. They treat Gateway like a program of its
// own: it gets no rights and no data in any other way.
type core struct{ routes http.Handler }

// pass hands a request on. A WebSocket or a stream ends with the context of r.
func (c core) pass(w http.ResponseWriter, r *http.Request, d devices.Device) {
	names := passed
	if u := r.Header.Get("Upgrade"); u != "" {
		if !strings.EqualFold(u, "websocket") {
			fail(w, http.StatusBadRequest, api.CodeInvalid, "only WebSockets are supported")
			return
		}
		names = slices.Concat(passed, upgrading)
	}
	header := http.Header{api.ClientHeader: {d.ID}}
	for _, name := range names {
		if v := r.Header.Values(name); len(v) > 0 {
			header[http.CanonicalHeaderKey(name)] = v
		}
	}
	if len(names) > len(passed) {
		header.Set("Connection", "Upgrade")
	}
	out := r.WithContext(r.Context()) // A copy.
	out.Header, out.Host, out.RemoteAddr = header, "core", ""
	a := &passing{to: w, ctx: r.Context(), header: http.Header{}}
	c.routes.ServeHTTP(a, out)
	a.end()
}

// Gateway decides about these, whatever a route says.
var own = []string{"Content-Security-Policy", "Referrer-Policy", "X-Content-Type-Options", "Set-Cookie"}

// passing is the answer to a browser, without what only Gateway may say.
type passing struct {
	to      http.ResponseWriter
	ctx     context.Context
	header  http.Header
	begun   bool
	refused bool // The browser was signed out before the answer began, and hears only that.
}

func (p *passing) Header() http.Header { return p.header }

// Unwrap lets http.ResponseController reach deadlines and the connection.
func (p *passing) Unwrap() http.ResponseWriter { return p.to }

func (p *passing) WriteHeader(status int) {
	if p.begun {
		return
	}
	p.begun = true
	if p.signedOut() {
		p.refused = true
		failed(p.to, devices.ErrSignedOut)
		return
	}
	h := p.to.Header()
	for name, v := range p.header {
		// Only the route knows what never changes, such as a picture with a version.
		if !slices.Contains(own, name) {
			h[name] = v
		}
	}
	p.to.WriteHeader(status)
}

func (p *passing) Write(data []byte) (int, error) {
	p.WriteHeader(http.StatusOK)
	if p.refused {
		return 0, devices.ErrSignedOut
	}
	return p.to.Write(data)
}

func (p *passing) FlushError() error {
	p.WriteHeader(http.StatusOK)
	return http.NewResponseController(p.to).Flush()
}

// Hijack leaves the connection to the route only as long as the request may run. The HTTP
// server does not know it any more, and the route may wait for the browser.
func (p *passing) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	p.begun = true
	conn, buffered, err := http.NewResponseController(p.to).Hijack()
	if err == nil {
		context.AfterFunc(p.ctx, func() { conn.Close() })
	}
	return conn, buffered, err
}

// end is for a route that has written nothing, perhaps because the request was ended.
func (p *passing) end() { p.WriteHeader(http.StatusOK) }

func (p *passing) signedOut() bool { return errors.Is(context.Cause(p.ctx), devices.ErrSignedOut) }

// drop has the other modules forget what is pending for a removed device. Anything but
// 204 means that it must be called again.
func (c core) drop(ctx context.Context, device string) error {
	a, err := c.call(ctx, "DELETE", "/v1/clients/"+url.PathEscape(device), http.Header{}, nil)
	if err == nil && a.status != http.StatusNoContent {
		err = fmt.Errorf("dropping what is pending for a device: status %d", a.status)
	}
	return err
}

// answer is what a route answers to Gateway's own code.
type answer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (a *answer) Header() http.Header { return a.header }

func (a *answer) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
}

func (a *answer) Write(data []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	return a.body.Write(data)
}

func (c core) call(ctx context.Context, method, target string, header http.Header, body []byte) (*answer, error) {
	r, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	r.Header, r.Host = header, "core"
	a := &answer{header: http.Header{}}
	c.routes.ServeHTTP(a, r)
	a.WriteHeader(http.StatusOK)
	return a, ctx.Err()
}

// CheckPreview and ConnectPreview are for the package previews.
func (c core) CheckPreview(ctx context.Context, device string, m previews.Member, port uint16) (string, time.Duration, error) {
	body, err := json.Marshal(api.CheckPreview{Port: port})
	if err != nil {
		return "", 0, err
	}
	a, err := c.call(ctx, "POST", previewsOf(m), http.Header{api.ClientHeader: {device}, "Content-Type": {"application/json"}}, body)
	if err != nil {
		return "", 0, err
	}
	if a.status != http.StatusOK {
		return "", 0, refusal(a.status, a.body.Bytes())
	}
	var p api.Preview
	if err := json.Unmarshal(a.body.Bytes(), &p); err != nil || p.Machine == "" {
		return "", 0, errors.Join(errors.New("the route did not name a Machine"), err)
	}
	return string(p.Machine), time.Duration(p.LeftMillis) * time.Millisecond, nil
}

// ConnectPreview opens a connection to the port. The route answers on one end of a pipe
// and then passes the bytes on. It ends when the other end is closed.
func (c core) ConnectPreview(ctx context.Context, device string, m previews.Member, machine string, port uint16) (_ net.Conn, err error) {
	r, err := http.NewRequest("GET", fmt.Sprintf("http://core%s/%d?machine=%s", previewsOf(m), port, url.QueryEscape(machine)), nil)
	if err != nil {
		return nil, err
	}
	r.Header = http.Header{api.ClientHeader: {device}, "Connection": {"Upgrade"}, "Upgrade": {"tcp"}}
	conn, far := net.Pipe()
	srv := &http.Server{Handler: c.routes}
	go func() { _ = srv.Serve(&single{conn: far}) }() // Returns at once. The connection goes on.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer func() {
		if !stop() && err == nil {
			err = ctx.Err()
		}
		if err != nil {
			conn.Close()
		}
	}()
	if err := r.Write(conn); err != nil {
		return nil, errors.Join(ctx.Err(), err)
	}
	in := bufio.NewReader(conn)
	res, err := http.ReadResponse(in, r)
	if err != nil {
		return nil, errors.Join(ctx.Err(), err)
	}
	if res.StatusCode != http.StatusSwitchingProtocols {
		body, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		if err != nil {
			return nil, err
		}
		return nil, refusal(res.StatusCode, body)
	}
	return bufferedConn{conn, in}, nil
}

// single is a listener with one connection.
type single struct{ conn net.Conn }

func (s *single) Accept() (net.Conn, error) {
	if c := s.conn; c != nil {
		s.conn = nil
		return c, nil
	}
	return nil, net.ErrClosed
}
func (s *single) Close() error   { return nil }
func (s *single) Addr() net.Addr { return &net.UnixAddr{} }

func previewsOf(m previews.Member) string {
	return "/v1/projects/" + url.PathEscape(m.Project) + "/members/" + url.PathEscape(m.ID) + "/previews"
}

// bufferedConn starts with what was read together with the answer.
type bufferedConn struct {
	net.Conn
	in *bufio.Reader
}

func (c bufferedConn) Read(p []byte) (int, error) { return c.in.Read(p) }

func refusal(status int, body []byte) error {
	var e api.Error
	if err := json.Unmarshal(body, &e); err != nil || e.Code == "" {
		return fmt.Errorf("the route answered with status %d", status)
	}
	return &previews.Refusal{Status: status, Code: e.Code, Message: e.Message}
}
