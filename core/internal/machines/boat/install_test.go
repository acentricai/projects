package boat

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acentricai/projects/internal/link"
)

func TestBoatInstallerStdinLimit(t *testing.T) {
	// The archive fits under 5 MB but its base64 representation does not.
	archive := bytes.Repeat([]byte{0, 255, 1, 2}, 1<<20)
	var interrupted atomic.Bool
	b := fakeBoat(t, func(w http.ResponseWriter, r *http.Request) {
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
	ctx := t.Context()
	_, err := b.exec(ctx, "bx", "owned", "wc -c", archive)
	var f *Failure
	if !errors.As(err, &f) || f.HTTP != 400 || f.Excerpt != "stdin" || err.Error() != link.ErrUnavailable.Error() {
		t.Fatal("wrong size rejection or unsafe error")
	}
	for i := 0; i < 2; i++ {
		out, err := b.installCommand(ctx, "bx", "owned", `sha256sum | cut -d' ' -f1`, archive)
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
