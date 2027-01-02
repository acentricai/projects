package boat

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestTemplateCommandIsolation(t *testing.T) {
	const token = "fake-github-secret"
	const script = "gh api user\n"
	b := fakeBoat(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /sandboxes/bx_template":
			fmt.Fprint(w, `{"ok":true,"sandbox":{"state":"running","id":"bx_template","labels":{"core-machine":"proof"}}}`)
		case "PATCH /sandboxes/bx_template":
			fmt.Fprint(w, `{"ok":true}`)
		case "POST /sandboxes/bx_template/commands":
			var request struct {
				Command, Stdin string
				Env            map[string]string
				Detached       bool
			}
			if json.NewDecoder(r.Body).Decode(&request) != nil || request.Env["GH_TOKEN"] != token || !request.Detached || strings.TrimSpace(request.Stdin) != strings.TrimSpace(script) || strings.Contains(request.Command, token) || strings.Contains(request.Command, "gh api") {
				t.Error("expected separate command environment and stdin")
			}
			fmt.Fprint(w, `{"ok":true,"processId":75}`)
		case "GET /sandboxes/bx_template/commands/75":
			if r.URL.Query().Get("tailBytes") != "32768" {
				t.Error("expected bounded logs")
			}
			fmt.Fprint(w, `{"ok":true,"status":"exited","exitCode":3,"stdout":"fake-github-secret","stderr":"failure"}`)
		default:
			t.Error("unexpected request", r.Method, r.URL.Path)
			http.Error(w, "unexpected", 500)
		}
	})
	var result string
	err := b.RunBuild(t.Context(), "bx_template", "proof", script, map[string]string{"GH_TOKEN": token}, func(v string) error { result = v; return nil })
	if err == nil || !strings.Contains(err.Error(), "status 3") || strings.Contains(result, token) || !strings.Contains(result, "failure") {
		t.Fatal("missing exit status or unsafe logs")
	}
}

func TestNamedSnapshot(t *testing.T) {
	b := fakeBoat(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /sandboxes/builder":
			fmt.Fprint(w, `{"ok":true,"sandbox":{"id":"builder","labels":{"core-machine":"key"}}}`)
		case "POST /saved-snapshots":
			var q struct {
				Name, SandboxID string
				Exact           bool
			}
			if json.NewDecoder(r.Body).Decode(&q) != nil || q.Name != "draft" || q.SandboxID != "builder" || !q.Exact {
				t.Error("not an exact save")
			}
			fmt.Fprint(w, `{"ok":true}`)
		case "GET /saved-snapshots/draft":
			fmt.Fprint(w, `{"ok":true,"snapshot":{"name":"draft","status":"ready","sourceSandboxId":"builder","snapshotId":"saved"}}`)
		case "DELETE /saved-snapshots/draft":
			w.WriteHeader(404)
			fmt.Fprint(w, `{"ok":false}`)
		default:
			t.Error("unexpected request", r.Method, r.URL.Path)
			w.WriteHeader(500)
		}
	})
	ctx := t.Context()
	if err := b.SaveSnapshot(ctx, "draft", "builder", "wrong"); err == nil {
		t.Fatal("saved from a foreign builder")
	}
	check(t, b.SaveSnapshot(ctx, "draft", "builder", "key"))
	snap, err := b.Snapshot(ctx, "draft")
	check(t, err)
	if snap.SnapshotID != "saved" || snap.SourceSandboxID != "builder" {
		t.Fatal(snap)
	}
	check(t, b.DeleteSnapshot(ctx, "draft"))
}
