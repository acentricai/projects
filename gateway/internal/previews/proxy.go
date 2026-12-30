package previews

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"

	"github.com/acentricai/projects/core/api"
)

// Cookies of Gateway. A program on a Machine neither sees nor sets them.
var ours = []string{cookieName, "__Host-projects", "projects-dev"}

func isOurs(name string) bool {
	for _, o := range ours {
		if strings.EqualFold(name, o) {
			return true
		}
	}
	return false
}

// proxy passes one request over a connection that Core opens just for it. So nothing
// that is kept open can end up at another Machine.
func (p *Previews) proxy(w http.ResponseWriter, r *http.Request, a access) {
	port := strconv.Itoa(int(a.port))
	local := "127.0.0.1:" + port
	proxy := &httputil.ReverseProxy{
		Transport: &http.Transport{
			DisableKeepAlives: true, DisableCompression: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return p.core.ConnectPreview(ctx, a.device, a.project, a.machine, a.port)
			},
		},
		FlushInterval: -1,
		ErrorLog:      log.New(io.Discard, "", 0), // Mistakes of the program are not ours.
		Rewrite: func(q *httputil.ProxyRequest) {
			q.Out.URL.Scheme, q.Out.URL.Host, q.Out.Host = "http", local, local
			q.Out.URL.RawQuery = q.In.URL.RawQuery // As it was, even if it is odd.
			h := q.Out.Header
			for name := range h {
				if strings.HasPrefix(name, "X-Forwarded-") {
					h.Del(name)
				}
			}
			for _, name := range []string{"Forwarded", "X-Real-Ip", "Via"} {
				h.Del(name)
			}
			keepCookies(h)
			// Many development servers accept only requests from their own page.
			if h.Get("Origin") == "https://"+q.In.Host {
				h.Set("Origin", "http://"+local)
			}
		},
		ModifyResponse: func(res *http.Response) error {
			if res.StatusCode == http.StatusSwitchingProtocols && !strings.EqualFold(res.Header.Get("Upgrade"), "websocket") {
				return errors.New("an unexpected protocol")
			}
			if to := res.Header.Get("Location"); to != "" && res.StatusCode/100 == 3 {
				to, err := redirect(to, r.Host, port)
				if err != nil {
					return err
				}
				res.Header.Set("Location", to)
			}
			p.clean(res)
			return nil
		},
		ErrorHandler: p.failed,
	}
	proxy.ServeHTTP(w, r)
}

func (p *Previews) failed(w http.ResponseWriter, r *http.Request, err error) {
	var refusal *Refusal
	switch {
	case r.Context().Err() != nil:
		p.refuse(w, http.StatusUnauthorized, signIn)
	case !errors.As(err, &refusal):
		p.refuse(w, http.StatusBadGateway, "The program on this port did not answer as a web server does.")
	case refusal.Status == http.StatusConflict || refusal.Status == http.StatusNotFound:
		p.refuse(w, http.StatusUnauthorized, signIn)
	case refusal.Code == api.CodeOffline || refusal.Code == api.CodeBusy: // The Machine, not the port.
		p.refuse(w, http.StatusServiceUnavailable, refusal.Message+".")
	case refusal.Status >= 500 || refusal.Status == http.StatusTooManyRequests:
		p.refuse(w, http.StatusBadGateway, refusal.Message+".")
	default:
		p.refuse(w, http.StatusBadGateway, "The preview is not available.")
	}
}

// keepCookies removes ours from a request and leaves the others exactly as they are.
func keepCookies(h http.Header) {
	var kept []string
	for _, line := range h.Values("Cookie") {
		for _, c := range strings.Split(line, ";") {
			c = strings.TrimSpace(c)
			if name, _, _ := strings.Cut(c, "="); c != "" && !isOurs(strings.TrimSpace(name)) {
				kept = append(kept, c)
			}
		}
	}
	h.Del("Cookie")
	if len(kept) > 0 {
		h.Set("Cookie", strings.Join(kept, "; "))
	}
}

// clean removes what would reach beyond the preview.
func (p *Previews) clean(res *http.Response) {
	h := res.Header
	cookies := res.Cookies()
	h.Del("Set-Cookie")
	for _, c := range cookies {
		if !isOurs(c.Name) {
			c.Domain = "" // Or other previews would get it.
			h.Add("Set-Cookie", c.String())
		}
	}
	for _, name := range []string{
		"Clear-Site-Data",           // Would delete the cookies of the whole site, and so sign out of Projects.
		"Strict-Transport-Security", // Decided by Gateway and its proxy.
		"Alt-Svc",
		"X-Frame-Options", // Would keep the web client from showing it.
	} {
		h.Del(name)
	}
	// Nothing stays readable in the browser after access has ended.
	h.Set("Cache-Control", "no-store")
	if h.Get("Referrer-Policy") == "" {
		h.Set("Referrer-Policy", "same-origin")
	}
	h.Add("Content-Security-Policy", p.frames()) // Holds together with that of the program.
}

var errRedirect = errors.New("a redirect to another address")

// redirect turns the program's own local address into that of the preview, always with
// HTTPS. It refuses every other address.
func redirect(to, host, port string) (string, error) {
	u, err := url.Parse(to)
	if err != nil || u.Opaque != "" || u.User != nil || strings.Contains(to, `\`) {
		return "", errRedirect
	}
	if u.Scheme == "" && !strings.HasPrefix(to, "//") {
		return to, nil
	}
	if u.Scheme != "" && u.Scheme != "http" && u.Scheme != "https" {
		return "", errRedirect
	}
	name, at := u.Hostname(), u.Port()
	if at == "" && u.Scheme != "https" {
		at = "80"
	}
	local := (name == "127.0.0.1" || name == "localhost" || name == "::1") && at == port
	if !local && !strings.EqualFold(u.Host, host) {
		return "", errRedirect
	}
	u.Scheme, u.Host = "https", host
	return u.String(), nil
}
