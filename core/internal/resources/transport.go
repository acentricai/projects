package resources

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// A URL may include a base path.
type Endpoint struct {
	URL string `json:"url"`
}

func (e Endpoint) valid() bool {
	if len(e.URL) > 4096 || strings.ContainsAny(e.URL, "?#\\ \t\r\n") {
		return false
	}
	u, err := url.Parse(e.URL)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if u.Port() != "" {
		n, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || n == 0 {
			return false
		}
	}
	// Cleartext is restricted to literal loopback addresses. Never trust
	// a DNS name to stay local between registration and subsequent calls.
	addr, err := netip.ParseAddr(u.Hostname())
	return u.Scheme == "https" || (u.Scheme == "http" && err == nil && addr.IsLoopback())
}

var bearerPattern = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)

func validToken(token string) bool {
	return token == "" || len(token) <= 8192 && bearerPattern.MatchString(token)
}

// Manager endpoints must use public HTTPS. The owner can explicitly
// configure private servers. Never infer that permission from the caller.
func (e Endpoint) external() bool {
	if !e.valid() {
		return false
	}
	u, _ := url.Parse(e.URL)
	if u.Scheme != "https" {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if addr, err := netip.ParseAddr(host); err == nil {
		return publicIP(addr)
	}
	return strings.Contains(host, ".") && !strings.HasSuffix(host, ".localhost") && !strings.HasSuffix(host, ".local")
}

var reservedNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

func publicIP(addr netip.Addr) bool {
	if addr.Zone() != "" {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	// Only global IPv6 space. Exclude local translation prefixes as well.
	if addr.Is6() && addr.As16()[0]&0xe0 != 0x20 {
		return false
	}
	for _, prefix := range reservedNetworks {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}

// ControlContext sees the numeric address selected by the dialer just
// before connect, including each fallback address and later DNS changes.
func externalDialer() *net.Dialer {
	return &net.Dialer{Timeout: 30 * time.Second, ControlContext: func(_ context.Context, _, target string, _ syscall.RawConn) error {
		addr, err := netip.ParseAddrPort(target)
		if err != nil || !publicIP(addr.Addr()) {
			return ErrDenied
		}
		return nil
	}}
}

// Use a fresh single-request transport for each operation. RoundTrip never
// follows redirects. No ambient proxy, cookie jar, shared idle socket or
// automatic replay can move a credential or repeat a tool invocation.
func (s *Service) request(parent context.Context, endpoint Endpoint, auth requestAuth, path string, in, out any, confirm func(context.Context) error) error {
	if !auth.ownerEndpoint && !endpoint.external() {
		return ErrDenied
	}
	token := auth.token
	if !endpoint.valid() || !validToken(token) {
		return ErrInvalid
	}
	method := http.MethodGet
	var body []byte
	if in != nil {
		method = http.MethodPost
		var err error
		body, err = json.Marshal(in)
		// JSON escaping can expand a valid 16 MiB text stream past
		// the wire limit. Re-encode the same bytes before dispatch.
		if c, ok := in.(call); ok && len(body) > MaxWire && c.Stdin != nil {
			c.StdinBase64 = []byte(*c.Stdin)
			c.Stdin = nil
			body, err = json.Marshal(c)
		}
		if err != nil || len(body) > MaxWire {
			return ErrInvalid
		}
	}
	timeout := time.Minute
	if path == "call" {
		timeout = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	failure := func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrUnavailable
	}
	base := strings.TrimRight(endpoint.URL, "/")
	tr := &http.Transport{
		DisableKeepAlives: true, DisableCompression: true,
		MaxResponseHeaderBytes: 64 << 10, TLSHandshakeTimeout: 15 * time.Second,
		TLSClientConfig: &tls.Config{RootCAs: s.roots},
		DialContext:     (&net.Dialer{Timeout: 30 * time.Second}).DialContext,
	}
	if !auth.ownerEndpoint {
		tr.DialContext = s.dialExternal
	}
	req, err := http.NewRequestWithContext(ctx, method, base+"/"+path, bytes.NewReader(body))
	if err != nil {
		return ErrInvalid
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if confirm != nil {
		// Check access after connecting, before sending headers or a body.
		guard, deny := context.WithCancelCause(ctx)
		defer deny(nil)
		trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
			if err := confirm(guard); err != nil {
				deny(err)
				_ = info.Conn.Close()
			}
		}}
		req = req.WithContext(httptrace.WithClientTrace(guard, trace))
	}
	res, err := tr.RoundTrip(req)
	if err != nil && req.Context().Err() != nil {
		return context.Cause(req.Context())
	}
	if err != nil {
		return failure()
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == 401 || res.StatusCode == 403:
		return ErrAuth
	case res.StatusCode < 200 || res.StatusCode >= 300:
		return ErrUnavailable
	case out == nil:
		return nil
	}
	limit := int64(MaxWire)
	if path == "tools" {
		limit = 1 << 20
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return failure()
	}
	if int64(len(data)) > limit || !utf8.Valid(data) {
		return ErrResponse
	}
	// Never include raw server responses, request URLs or transport errors
	// in errors that can eventually reach a caller.
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil || d.Decode(new(any)) != io.EOF {
		return ErrResponse
	}
	return nil
}
