package tools

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/internal/link/protocol"
)

func TestInvalidToolRequests(t *testing.T) {
	r := New()
	for _, path := range []string{"fail", "invalid"} {
		err := r.Register(Command{
			Path: path, Summary: "Test failure",
			Allowed: func(context.Context, id.Host) bool { return true },
			Run: func(context.Context, Call) (protocol.Result, error) {
				if path == "fail" {
					return protocol.Result{Stdout: []byte("private")}, errors.New("private error")
				}
				return protocol.Result{ExitCode: 256, Stderr: []byte("private")}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	h := r.handler("host")
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{}`, 400},
		{`{"args":["ping"]}{}`, 400},
		{`{"args":["ping"],"user":"human"}`, 400},
		{`{"args":["ping"],"stdin":"!!!"}`, 400},
		{`{"args":["pi\u0000ng"]}`, 400},
		{`{"args":["fail"]}`, 500},
		{`{"args":["invalid"]}`, 500},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", protocol.ToolsPath, strings.NewReader(tc.body)))
		if w.Code != tc.status || strings.Contains(w.Body.String(), "private") {
			t.Errorf("request %s returned %d %s", tc.body, w.Code, w.Body.String())
		}
	}
}

func TestEventWatchInterruptedSession(t *testing.T) {
	for _, interrupted := range []bool{true, false} {
		ctx, cancel := context.WithCancel(t.Context())
		r := New()
		err := r.Register(Command{Path: "event watch", Summary: "Watch",
			Allowed: func(context.Context, id.Host) bool { return true },
			Run: func(context.Context, Call) (protocol.Result, error) {
				if interrupted {
					cancel()
				}
				return protocol.Result{ExitCode: 1, Stderr: []byte("command failed")}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		r.handler("host").ServeHTTP(w, httptest.NewRequestWithContext(ctx, "POST", protocol.ToolsPath, strings.NewReader(`{"args":["event","watch"]}`)))
		cancel()
		want := http.StatusOK
		if interrupted {
			want = http.StatusServiceUnavailable
		}
		if w.Code != want {
			t.Fatalf("interrupted=%v got %d want %d", interrupted, w.Code, want)
		}
	}
}
