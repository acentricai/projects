package server

import (
	"bufio"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCompress(t *testing.T) {
	payload := strings.Repeat("const projects = 'fast';\n", 40)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /app.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("ETag", `"abc"`)
		_, _ = io.WriteString(w, payload)
	})
	mux.HandleFunc("GET /tiny.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body := `{"ok":true}`
		w.Header().Set("Content-Length", "11")
		_, _ = io.WriteString(w, body)
	})
	mux.HandleFunc("GET /font.woff2", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "font/woff2")
		_, _ = io.WriteString(w, payload)
	})
	srv := httptest.NewServer(compress(mux))
	defer srv.Close()

	get := func(path, acceptEncoding string) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequest("GET", srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		// Disable net/http automatic gzip so we inspect raw wire headers and bytes.
		req.Header.Set("Accept-Encoding", acceptEncoding)
		tr := &http.Transport{DisableCompression: true}
		defer tr.CloseIdleConnections()
		res, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		return res, body
	}

	// Compresses JS when gzip is accepted, weakens ETag, and sets Vary.
	res, raw := get("/app.js", "gzip, deflate, br")
	if res.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip, got %q", res.Header.Get("Content-Encoding"))
	}
	if !strings.Contains(res.Header.Get("Vary"), "Accept-Encoding") {
		t.Fatalf("missing Vary: %q", res.Header.Get("Vary"))
	}
	if res.Header.Get("ETag") != `W/"abc"` {
		t.Fatalf("ETag not weakened: %q", res.Header.Get("ETag"))
	}
	if len(raw) >= len(payload) {
		t.Fatalf("expected compressed payload smaller than %d, got %d", len(payload), len(raw))
	}
	gz, err := gzip.NewReader(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(gz)
	if err != nil || string(got) != payload {
		t.Fatalf("gunzip mismatch: err=%v len=%d", err, len(got))
	}

	// Skips gzip when refused (q=0) or absent.
	for _, ae := range []string{"", "identity", "gzip;q=0", "br, gzip; q=0.0"} {
		res, body := get("/app.js", ae)
		if res.Header.Get("Content-Encoding") != "" || string(body) != payload {
			t.Fatalf("ae=%q: encoding=%q len=%d", ae, res.Header.Get("Content-Encoding"), len(body))
		}
	}

	// Skips tiny payloads and already-compressed formats.
	for _, path := range []string{"/tiny.json", "/font.woff2"} {
		res, _ := get(path, "gzip")
		if res.Header.Get("Content-Encoding") != "" {
			t.Fatalf("%s unexpectedly compressed: %q", path, res.Header.Get("Content-Encoding"))
		}
	}
}

func TestCompressSkipsEventStreamAndNeverBuffers(t *testing.T) {
	second := make(chan struct{})
	srv := httptest.NewServer(compress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, "data: first\n\n")
		_ = http.NewResponseController(w).Flush()
		select {
		case <-second:
			_, _ = io.WriteString(w, "data: second\n\n")
			_ = http.NewResponseController(w).Flush()
		case <-r.Context().Done():
		}
	})))
	defer srv.Close()

	req, err := http.NewRequest("GET", srv.URL+"/v1/changes", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept-Encoding", "gzip")
	tr := &http.Transport{DisableCompression: true}
	defer tr.CloseIdleConnections()
	res, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()

	if enc := res.Header.Get("Content-Encoding"); enc != "" {
		t.Fatalf("SSE must never be compressed, got %q", enc)
	}
	// Must receive first event immediately while server is still blocked on second.
	br := bufio.NewReader(res.Body)
	line, err := br.ReadString('\n')
	if err != nil || line != "data: first\n" {
		t.Fatalf("expected immediate first SSE line, got %q (err=%v)", line, err)
	}
	close(second)
	_, _ = br.ReadString('\n') // blank separator
	line, err = br.ReadString('\n')
	if err != nil || line != "data: second\n" {
		t.Fatalf("expected second SSE line, got %q (err=%v)", line, err)
	}
}
