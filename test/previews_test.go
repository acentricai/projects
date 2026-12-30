package test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coder/websocket"
)

// A paired browser sees a web server on a real Host, through Gateway and Core.
func TestPreview(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.boot(t, "core")
	m := l.attach(t, l.install(t))
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/echo" {
			conn, err := websocket.Accept(w, r, nil)
			if err == nil {
				_ = conn.Write(r.Context(), websocket.MessageText, []byte("socket ready"))
				_ = conn.Close(websocket.StatusNormalClosure, "")
			}
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		fmt.Fprintf(w, "%s %s %q", r.Host, r.RequestURI, r.Header.Get("Cookie"))
	}))
	defer app.Close()
	port := app.Listener.Addr().(*net.TCPAddr).Port
	l.crash(t)
	project := l.addProject(t, m)
	l.boot(t, "core")
	l.waitForHost(t)

	address := freeAddress(t)
	const origin = "https://projects.example.test"
	state := t.TempDir()
	check(t, os.Chmod(state, 0700))
	start(t, "gateway", "-listen", address, "-origin", origin, "-core", filepath.Join(l.dir, "client.sock"), "-state", state)
	browser := pairedAt(t, state, origin, address)

	res, err := browser.Post(origin+"/v1/projects/"+project+"/manager/previews", "application/json", strings.NewReader(fmt.Sprintf(`{"port":%d}`, port)))
	check(t, err)
	var ticket struct{ Origin, Ticket string }
	check(t, json.NewDecoder(res.Body).Decode(&ticket))
	res.Body.Close()
	if !strings.HasSuffix(ticket.Origin, ".preview.projects.example.test") {
		t.Fatal(res.Status, ticket.Origin)
	}
	res, err = browser.Post(ticket.Origin+"/.well-known/projects-preview", "text/plain", strings.NewReader(ticket.Ticket))
	check(t, err)
	res.Body.Close()
	if res.StatusCode != 204 {
		t.Fatal(res.Status)
	}
	// From here on like the page itself, whose origin is that of the preview.
	page := &http.Client{Jar: browser.Jar, Transport: originTransport{ticket.Origin, address}}
	res, err = page.Post(ticket.Origin+"/a?b=c", "text/plain", strings.NewReader(strings.Repeat("x", 1<<20)))
	check(t, err)
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if want := fmt.Sprintf(`127.0.0.1:%d /a?b=c ""`, port); err != nil || string(body) != want {
		t.Fatalf("%s %q, want %q (%v)", res.Status, body, want, err)
	}
	conn, _, err := websocket.Dial(context.Background(), ticket.Origin+"/echo", &websocket.DialOptions{HTTPClient: page})
	check(t, err)
	defer conn.CloseNow()
	if _, data, err := conn.Read(t.Context()); err != nil || string(data) != "socket ready" {
		t.Fatal(string(data), err)
	}
}
