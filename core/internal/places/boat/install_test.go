package boat

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/internal/link"
)

func TestBoatInstallerStdinLimit(t *testing.T) {
	// The archive fits under 5 MB but its base64 representation does not.
	archive := bytes.Repeat([]byte{0, 255, 1, 2}, 1<<20)
	var interrupted atomic.Bool
	key := rand.Text()
	b := fakeBoat(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(403)
			return
		}
		switch r.URL.Path {
		case "/sandboxes/bx":
			fmt.Fprint(w, `{"ok":true,"sandbox":{"id":"bx","labels":{"core-machine":"owned"}}}`)
		case "/sandboxes/bx/commands":
			var req struct{ Command, Stdin string }
			if json.NewDecoder(r.Body).Decode(&req) != nil {
				t.Error("bad command")
				w.WriteHeader(400)
				return
			}
			if len(req.Stdin) > 5_000_000 {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"ok":false,"error":"stdin too large; private data"}`)
				return
			}
			if strings.Contains(req.Command, ">>") && !interrupted.Swap(true) {
				fmt.Fprint(w, `{"ok":true,"exitCode":1,"stderr":"private data: Permission denied"}`)
				return
			}
			cmd := exec.CommandContext(r.Context(), "sh", "-c", req.Command)
			cmd.Stdin = strings.NewReader(req.Stdin)
			out, err := cmd.Output()
			if err != nil {
				t.Error(err)
				w.WriteHeader(500)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"ok": true, "exitCode": 0, "stdout": string(out)})
		default:
			t.Error("unexpected request")
			w.WriteHeader(400)
		}
	})
	b.SetKey(key)
	ctx := t.Context()
	_, err := b.exec(ctx, "bx", "owned", "wc -c", archive)
	var f *failure
	if !errors.As(err, &f) || f.HTTP != 400 || f.Excerpt != "stdin" || err.Error() != link.ErrUnavailable.Error() {
		t.Fatal("wrong size rejection or unsafe error")
	}
	for i := 0; i < 2; i++ {
		out, err := b.installCommand(ctx, "bx", "owned", `if command -v sha256sum >/dev/null; then sha256sum; else shasum -a 256; fi | cut -d' ' -f1`, archive)
		if i == 0 {
			if !errors.As(err, &f) || f.Exit == nil || *f.Exit != 1 || f.Excerpt != "Permission denied" {
				t.Fatal("expected second part to fail safely")
			}
			continue
		}
		check(t, err)
		if strings.TrimSpace(string(out)) != fmt.Sprintf("%x", sha256.Sum256(archive)) {
			t.Fatal("retry changed archive")
		}
	}
}

func TestInstallDiagnostics(t *testing.T) {
	b := fakeBoat(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sandboxes/bx":
			fmt.Fprint(w, `{"ok":true,"sandbox":{"id":"bx","state":"running","labels":{"core-machine":"owned"}}}`)
		case "/sandboxes/bx/host":
			fmt.Fprint(w, `{"ok":true,"url":"https://private.example/hidden"}`)
		case "/sandboxes/bx/commands":
			fmt.Fprint(w, `{"ok":true,"exitCode":77,"stdout":"hidden output","stderr":"Permission denied: hidden path"}`)
		default:
			t.Error("unexpected request")
			w.WriteHeader(400)
		}
	})
	b.Deploy = &hosts.Deployer{Dir: t.TempDir(), Core: &hosts.Service{}}
	err := b.Install(t.Context(), places.Ref{ID: "bx", Key: "owned"}, places.Program{Version: "v0.0.1", Accept: func(context.Context, places.Host) error {
		t.Fatal("accepted failed installation")
		return nil
	}})
	if !errors.Is(err, problem.Unavailable) || strings.Contains(err.Error(), "hidden") {
		t.Fatal("wrong public error")
	}
	var logs bytes.Buffer
	slog.New(slog.NewTextHandler(&logs, nil)).Warn("failed", "place", err)
	got := logs.String()
	if strings.Contains(got, "hidden") || !strings.Contains(got, "Permission denied") || !strings.Contains(got, "exit=77") || !strings.Contains(got, "stage=") {
		t.Fatal("unsafe or missing diagnostics")
	}
}
