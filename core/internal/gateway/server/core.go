package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/gateway/internal/devices"
	"github.com/acentricai/projects/gateway/internal/previews"
)

// Core sees only these headers of a browser. In particular no cookies, nothing
// from proxies and no client header that Gateway did not set.
var passed = []string{
	"Accept", "Content-Type", api.KeyHeader, "Last-Event-ID",
	"Connection", "Upgrade", "Sec-WebSocket-Key", "Sec-WebSocket-Version", "Sec-WebSocket-Protocol", "Sec-WebSocket-Extensions",
}

// core is the connection to client.sock.
type core struct {
	socket    string
	transport *http.Transport
	proxy     *httputil.ReverseProxy
}

type deviceKey struct{}

func newCore(socket string) *core {
	c := &core{socket: socket, transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", socket)
		},
		MaxIdleConns:        64,
		MaxIdleConnsPerHost: 64,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  true, // Core would only see a header that no browser sent.
	}}
	c.proxy = &httputil.ReverseProxy{
		Transport: c.transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host, r.Out.Host = "http", "core", "core"
			header := http.Header{}
			for _, name := range passed {
				if v := r.Out.Header.Values(name); len(v) > 0 {
					header[http.CanonicalHeaderKey(name)] = v
				}
			}
			header.Set(api.ClientHeader, r.In.Context().Value(deviceKey{}).(string))
			header["User-Agent"] = nil // Or Go adds its own.
			r.Out.Header = header
		},
		ModifyResponse: func(res *http.Response) error {
			// Only Core knows what never changes, such as a picture with a version.
			if res.Header.Get("Cache-Control") == "" {
				res.Header.Set("Cache-Control", "no-store")
			}
			// Gateway decides about these.
			for _, name := range []string{"Content-Security-Policy", "Referrer-Policy", "X-Content-Type-Options", "Set-Cookie"} {
				res.Header.Del(name)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			w.Header().Set("Cache-Control", "no-store")
			if errors.Is(context.Cause(r.Context()), devices.ErrSignedOut) {
				failed(w, devices.ErrSignedOut)
				return
			}
			if r.Context().Err() == nil {
				slog.Error("Core did not answer", "error", err)
			}
			fail(w, http.StatusBadGateway, api.CodeUnavailable, "Core is not running")
		},
	}
	return c
}

// pass sends a request on. A WebSocket or a stream ends with the context of r.
func (c *core) pass(w http.ResponseWriter, r *http.Request, d devices.Device) {
	if u := r.Header.Get("Upgrade"); u != "" && !strings.EqualFold(u, "websocket") {
		fail(w, http.StatusBadRequest, api.CodeInvalid, "only WebSockets are supported")
		return
	}
	w.Header().Del("Cache-Control") // The answer brings its own.
	c.proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), deviceKey{}, d.ID)))
}

// drop has Core forget what is pending for a removed device. Anything but 204
// means that it must be called again.
func (c *core) drop(ctx context.Context, device string) error {
	r, err := http.NewRequestWithContext(ctx, "DELETE", "http://core/v1/clients/"+url.PathEscape(device), nil)
	if err != nil {
		return err
	}
	res, err := c.transport.RoundTrip(r)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		return fmt.Errorf("Core answered %s", res.Status)
	}
	return nil
}

// CheckPreview and ConnectPreview are for the package previews.
func (c *core) CheckPreview(ctx context.Context, device string, m previews.Member, port uint16) (string, time.Duration, error) {
	body, err := json.Marshal(api.CheckPreview{Port: port})
	if err != nil {
		return "", 0, err
	}
	r, err := http.NewRequestWithContext(ctx, "POST", previewsOf(m), bytes.NewReader(body))
	if err != nil {
		return "", 0, err
	}
	r.Header.Set(api.ClientHeader, device)
	r.Header.Set("Content-Type", "application/json")
	res, err := c.transport.RoundTrip(r)
	if err != nil {
		return "", 0, noAnswer(ctx, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", 0, refusal(res)
	}
	var p api.Preview
	if err := json.UnmarshalRead(res.Body, &p); err != nil || p.Machine == "" {
		return "", 0, errors.Join(errors.New("Core did not name a Machine"), err)
	}
	return string(p.Machine), time.Duration(p.LeftMillis) * time.Millisecond, nil
}

func (c *core) ConnectPreview(ctx context.Context, device string, m previews.Member, machine string, port uint16) (_ net.Conn, err error) {
	r, err := http.NewRequest("GET", fmt.Sprintf("%s/%d?machine=%s", previewsOf(m), port, url.QueryEscape(machine)), nil)
	if err != nil {
		return nil, err
	}
	r.Header = http.Header{api.ClientHeader: {device}, "Connection": {"Upgrade"}, "Upgrade": {"tcp"}}
	conn, err := new(net.Dialer).DialContext(ctx, "unix", c.socket)
	if err != nil {
		return nil, noAnswer(ctx, err)
	}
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
		return nil, noAnswer(ctx, err)
	}
	in := bufio.NewReader(conn)
	res, err := http.ReadResponse(in, r)
	if err != nil {
		return nil, noAnswer(ctx, err)
	}
	if res.StatusCode != http.StatusSwitchingProtocols {
		return nil, refusal(res)
	}
	return bufferedConn{conn, in}, nil
}

func previewsOf(m previews.Member) string {
	return "http://core/v1/projects/" + url.PathEscape(m.Project) + "/members/" + url.PathEscape(m.ID) + "/previews"
}

// bufferedConn starts with what was read together with the answer.
type bufferedConn struct {
	net.Conn
	in *bufio.Reader
}

func (c bufferedConn) Read(p []byte) (int, error) { return c.in.Read(p) }

func noAnswer(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	slog.Error("Core did not answer", "error", err)
	return &previews.Refusal{Status: http.StatusBadGateway, Code: api.CodeUnavailable, Message: "Core is not running"}
}

func refusal(res *http.Response) error {
	var e api.Error
	if err := json.UnmarshalRead(io.LimitReader(res.Body, 64<<10), &e); err != nil || e.Code == "" {
		return fmt.Errorf("Core answered %s", res.Status)
	}
	return &previews.Refusal{Status: res.StatusCode, Code: e.Code, Message: e.Message}
}
