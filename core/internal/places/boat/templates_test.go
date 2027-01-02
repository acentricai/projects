package boat

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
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
			fmt.Fprint(w, `{"ok":true,"status":"exited","exitCode":3,"stdout":"fake-github-secret other-value","stderr":"failure other"}`)
		default:
			t.Error("unexpected request", r.Method, r.URL.Path)
			http.Error(w, "unexpected", 500)
		}
	})
	var result string
	env := map[string]string{"GH_TOKEN": token, "FIRST": "other", "SECOND": "other-value", "EMPTY": ""}
	err := b.Run(t.Context(), places.Ref{ID: "bx_template", Key: "proof"}, script, env, func(v string) error { result = v; return nil })
	var exit places.ExitError
	if !errors.As(err, &exit) || exit.Code != 3 || result != "[redacted] [redacted]failure [redacted]" {
		t.Fatal("missing exit status or unsafe logs")
	}
}

func TestNamedSnapshot(t *testing.T) {
	var posts atomic.Int32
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
			posts.Add(1)
			w.WriteHeader(502) // Boat saved the disk but Core lost the reply.
		case "GET /saved-snapshots/draft":
			if posts.Load() == 0 {
				w.WriteHeader(404)
				fmt.Fprint(w, `{"ok":false}`)
				return
			}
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
	if err := b.Save(ctx, places.Ref{ID: "builder", Key: "wrong"}, "draft"); !errors.Is(err, problem.Conflict) {
		t.Fatal("saved from a foreign builder")
	}
	r := places.Ref{ID: "builder", Key: "key"}
	if err := b.Save(ctx, r, "draft"); !errors.Is(err, problem.Unavailable) {
		t.Fatal(err)
	}
	check(t, b.Save(ctx, r, "draft"))
	progress, err := b.Saved(ctx, "draft")
	check(t, err)
	if progress != places.Saved || posts.Load() != 1 {
		t.Fatal(progress, posts.Load())
	}
	check(t, b.Forget(ctx, "draft"))
}

func TestSnapshotNameTaken(t *testing.T) {
	for _, tc := range []struct {
		status   string
		progress places.Progress
	}{{"saving", places.Saving}, {"ready", places.Saved}, {"failed", places.Failed}} {
		t.Run(tc.status, func(t *testing.T) {
			b := fakeBoat(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /sandboxes/builder":
					fmt.Fprint(w, `{"ok":true,"sandbox":{"id":"builder","labels":{"core-machine":"key"}}}`)
				case "GET /saved-snapshots/draft":
					fmt.Fprintf(w, `{"ok":true,"snapshot":{"name":"draft","status":%q,"sourceSandboxId":"other","snapshotId":"saved"}}`, tc.status)
				default:
					t.Error("tried to replace an existing snapshot")
					w.WriteHeader(500)
				}
			})
			if err := b.Save(t.Context(), places.Ref{ID: "builder", Key: "key"}, "draft"); !errors.Is(err, problem.Conflict) {
				t.Fatal(err)
			}
			if got, err := b.Saved(t.Context(), "draft"); got != tc.progress || err != nil {
				t.Fatal(got, err)
			}
		})
	}
}
