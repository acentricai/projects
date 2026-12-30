package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/gateway/internal/devices"
)

// clientHeader tells Core which device asks. It gives no rights.
const clientHeader = "Projects-Client"

// Core sees only these headers of a browser. In particular no cookies, nothing
// from proxies and no client header that Gateway did not set.
var passed = []string{
	"Accept", "Content-Type", api.KeyHeader, "Last-Event-ID",
	"Connection", "Upgrade", "Sec-WebSocket-Key", "Sec-WebSocket-Version", "Sec-WebSocket-Protocol", "Sec-WebSocket-Extensions",
}

// core is the connection to client.sock.
type core struct {
	transport *http.Transport
	proxy     *httputil.ReverseProxy
}

type deviceKey struct{}

func newCore(socket string) *core {
	c := &core{transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", socket)
		},
		DisableCompression: true, // Core would only see a header that no browser sent.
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
			header.Set(clientHeader, r.In.Context().Value(deviceKey{}).(string))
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
