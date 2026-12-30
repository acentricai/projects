package antigravity

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
)

func TestMCPListener(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	p := &Provider{listen: net.Listen}
	b, err := p.startTools(&client{ctx: ctx, fail: cancel}, nil, fixtureRequest("run").Tools, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	const ping = `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	send := func(t *testing.T, body string, edit func(*http.Request), want int) string {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, "POST", "http://"+b.host+"/mcp", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+b.token)
		if edit != nil {
			edit(r)
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatal(resp.StatusCode, err)
		}
		return string(data)
	}
	for name, edit := range map[string]func(*http.Request){
		"host":           func(r *http.Request) { r.Host = "localhost" },
		"path":           func(r *http.Request) { r.URL.Path = "/" },
		"method":         func(r *http.Request) { r.Method = "GET" },
		"origin":         func(r *http.Request) { r.Header.Set("Origin", "https://other.example") },
		"blank origin":   func(r *http.Request) { r.Header.Set("Origin", "") },
		"missing auth":   func(r *http.Request) { r.Header.Del("Authorization") },
		"wrong auth":     func(r *http.Request) { r.Header.Set("Authorization", "Bearer wrong") },
		"duplicate auth": func(r *http.Request) { r.Header.Add("Authorization", "Bearer wrong") },
	} {
		t.Run(name, func(t *testing.T) { send(t, ping, edit, 403) })
	}
	send(t, ping+ping, nil, 400)
	send(t, ping+strings.Repeat(" ", 8<<20), nil, 400)
	send(t, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil, 202)
	send(t, ping, nil, 200)
	reply := send(t, `{"id":2,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`, nil, 200)
	if !strings.Contains(reply, `"protocolVersion":"2025-03-26"`) || !strings.Contains(reply, `"tools":{}`) {
		t.Fatal("bad discovery")
	}
}
