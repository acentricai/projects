package test

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/api"
)

// startGateway returns its state directory.
func startGateway(t *testing.T, address, client string) (state string) {
	t.Helper()
	state, err := os.MkdirTemp("", "gateway")
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(state) })
	start(t, "gateway", "-listen", address, "-origin", "http://"+address, "-core", client, "-state", state)
	return state
}

// pairedBrowser pairs like a person who starts "gateway pair" on the server.
func pairedBrowser(t *testing.T, state, address string) *http.Client {
	t.Helper()
	return pairedAt(t, state, "http://"+address, address)
}

// pairedAt is for a Gateway that has another origin than its address.
func pairedAt(t *testing.T, state, origin, address string) *http.Client {
	t.Helper()
	var key string
	eventually(t, func() error {
		out, err := exec.Command(filepath.Join(bin, "gateway"), "pair", "-state", state, "-key-only").Output()
		key = strings.TrimSpace(string(out))
		return err
	})
	jar, err := cookiejar.New(nil)
	check(t, err)
	c := &http.Client{Jar: jar, Transport: originTransport{origin, address}}
	res, err := c.Post(origin+"/api/pair", "application/json", strings.NewReader(`{"key":"`+key+`","name":"Test"}`))
	check(t, err)
	defer res.Body.Close()
	if res.StatusCode != 201 {
		body, _ := io.ReadAll(res.Body)
		t.Fatal(res.Status, string(body))
	}
	return c
}

// originTransport sends the header that browsers add, and every request to address.
// It takes HTTPS too, as Caddy does in front of Gateway.
type originTransport struct{ origin, address string }

func (o originTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Origin", o.origin)
	r.URL.Scheme = "http"
	return (&http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "tcp", o.address)
	}}).RoundTrip(r)
}

// With the real programs: strangers get nothing, a paired browser gets no route
// that is not for browsers, and signing out ends its stream.
func TestGateway(t *testing.T) {
	dir, err := os.MkdirTemp("", "core")
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	client, address := filepath.Join(dir, "client.sock"), freeAddress(t)
	base := "http://" + address
	start(t, "core", "-state", dir, "-client", client)
	browser := pairedBrowser(t, startGateway(t, address, client), address)

	code := func(c *http.Client, method, path string) int {
		t.Helper()
		r, err := http.NewRequest(method, base+path, nil)
		check(t, err)
		res, err := c.Do(r)
		check(t, err)
		defer res.Body.Close()
		return res.StatusCode
	}
	for _, r := range api.Routes {
		path := strings.NewReplacer("{", "", "}", "").Replace(r.Path)
		if r.For == api.Browser {
			if got := code(&http.Client{Transport: originTransport{base, address}}, r.Method, path); got != 401 {
				t.Errorf("%s without pairing: %d", r.Pattern(), got)
			}
		} else if got := code(browser, r.Method, path); r.Pattern() == "POST /v1/projects/{project}/members/{member}/previews" {
			if got != 415 { // Gateway has a route of its own there, and no body came.
				t.Errorf("Gateway's %s: %d", r.Pattern(), got)
			}
		} else if got != 404 {
			t.Errorf("%s, which is for %s: %d", r.Pattern(), r.For, got)
		}
	}

	var res *http.Response
	eventually(t, func() (err error) {
		if res, err = browser.Get(base + "/v1/changes"); err != nil {
			return err
		}
		if res.StatusCode != 200 {
			res.Body.Close()
			return io.ErrUnexpectedEOF
		}
		return nil
	})
	defer res.Body.Close()
	stream := bufio.NewReader(res.Body)
	first, err := stream.ReadString('\n')
	if err != nil || first != "event: start\n" {
		t.Fatal(first, err)
	}
	if got := code(browser, "DELETE", "/api/session"); got != 204 {
		t.Fatal(got)
	}
	_, _ = io.Copy(io.Discard, stream) // Ends, or the test takes too long.
	if got := code(browser, "GET", "/v1/status"); got != 401 {
		t.Fatal(got)
	}
}
