package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acentricai/projects/internal/link/protocol"
)

func TestEventWatchStream(t *testing.T) {
	// Keep the Unix socket path short even under a long macOS temporary root.
	dir, err := os.MkdirTemp("/tmp", "watch-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "tools.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TOOLS_SOCKET", sock)
	t.Setenv(protocol.InvocationEnv, "watcher")
	var calls atomic.Int32
	base := []string{"event", "watch", "--type", "member.created"}
	pages := []struct{ after, page string }{
		{"", `{"cursor":20,"events":[]}`},
		{"--after=20", "interrupted"},
		{"--after=20", `{"cursor":25,"events":[]}`},
		{"--after=25", `{"cursor":30,"events":[{"id":"e27"},{"id":"e30"}]}`},
		{"--after=30", `{"cursor":35,"events":[{"id":"e35"}]}`},
		{"--after=35", ""},
	}
	server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(calls.Add(1)) - 1
		var req protocol.Request
		if n >= len(pages) || !protocol.Decode(r.Body, &req) || req.Invocation != "watcher" {
			t.Error("unexpected watch request")
			w.WriteHeader(400)
			return
		}
		want := slices.Clone(base)
		page := pages[n]
		if page.after != "" {
			want = append(want, page.after)
		}
		if !slices.Equal(req.Args, want) {
			t.Errorf("got %v want %v", req.Args, want)
		}
		if page.page == "interrupted" {
			http.Error(w, "tools session interrupted", http.StatusServiceUnavailable)
			return
		}
		result := protocol.Result{Stdout: []byte(page.page)}
		if page.page == "" {
			result = protocol.Result{ExitCode: 1, Stderr: []byte("denied")}
		}
		json.NewEncoder(w).Encode(result)
	})}
	go server.Serve(ln)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var out, stderr bytes.Buffer
	code := runTools(ctx, base, nil, &out, &stderr)
	if code != 1 || stderr.String() != "denied" || out.String() != "{\"id\":\"e27\"}\n{\"id\":\"e30\"}\n{\"id\":\"e35\"}\n" {
		t.Fatalf("exit %d stderr %q stdout %q", code, stderr.String(), out.String())
	}
}
