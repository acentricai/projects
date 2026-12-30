//go:build e2e

package codex

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
)

func TestNativeRollback(t *testing.T) {
	for _, mode := range []string{"same-worker", "restart"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			var requests, tools atomic.Int32
			home := t.TempDir()
			url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
				checkLookupOnly(t, in)
				n := requests.Add(1)
				switch n {
				case 1:
					emit(w, 100, call("kept"))
				case 2:
					emit(w, 110, message("earlier"))
				case 3:
					emit(w, 120, message("latest"))
				case 4:
					emit(w, 130, call("interrupted"))
				case 5, 6:
					var text, outputs []string
					for _, item := range in.Input {
						for _, block := range item.Content {
							if item.Role != "developer" {
								text = append(text, block.Text)
							}
						}
						if item.Type == "function_call_output" {
							outputs = append(outputs, item.Output)
						}
					}
					want := []string{"kept-result"}
					if n == 6 {
						want = append(want, "next-result")
					}
					if !slices.Equal(text, []string{"first", "earlier", "second", "latest", "follow"}) || !slices.Equal(outputs, want) {
						t.Errorf("wrong fork history %q outputs %q", text, outputs)
					}
					if n == 5 {
						emit(w, 140, call("next"))
						return
					}
					emit(w, 150, message("done"))
				default:
					t.Error("unexpected inference")
					w.WriteHeader(400)
				}
			})
			open := func() *Provider { return openFixture(t, Options{Profile: provider.Profile{Home: home}}, url) }
			p := open()
			req := request("session")
			key := digest([]byte(req.SessionID))
			refused := errors.New("stop before effect")
			h := provider.Handlers{OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
				tools.Add(1)
				if c.ID == "interrupted" {
					return provider.ToolResult{}, refused
				}
				return provider.ToolResult{Text: c.ID + "-result"}, nil
			}}
			for _, input := range []string{"first", "second"} {
				req.Input = input
				if _, err := p.Run(ctx, req, h); err != nil {
					t.Fatal(err)
				}
			}
			committed := p.profile.lookup(key)
			req.Input = "discard this"
			if _, err := p.Run(ctx, req, h); !errors.Is(err, refused) {
				t.Fatal(err)
			}
			if mode == "restart" {
				p.Close()
				p = open()
			}
			before := p.profile.lookup(key)
			report, err := p.InspectRecovery(ctx, req.SessionID)
			if err != nil || !report.CanRollback || !report.CanRestore {
				t.Fatal(report, err)
			}
			if mode == "restart" {
				// Force publication failure after the fork. The next process must
				// see the original blocked thread and be able to retry rollback.
				index := p.profile.index
				p.profile.index = filepath.Join(home, "missing", "sessions.json")
				err := p.Rollback(ctx, req.AccountID, req.SessionID)
				p.profile.index = index
				if err == nil || !reflect.DeepEqual(p.profile.lookup(key), before) {
					t.Fatal("failure lost the pending marker", err)
				}
				p.Close()
				p = open()
				if !reflect.DeepEqual(p.profile.lookup(key), before) {
					t.Fatal("failed rollback escaped to disk")
				}
			}
			if err := p.Rollback(ctx, req.AccountID, req.SessionID); err != nil {
				t.Fatal(err)
			}
			fork := p.profile.lookup(key)
			if fork.Thread == "" || fork.Thread == committed.Thread {
				t.Fatal("no new native thread")
			}
			committed.Thread = fork.Thread
			if !reflect.DeepEqual(fork, committed) {
				t.Fatal("checkpoint or usage changed", fork, committed)
			}
			if requests.Load() != 4 || tools.Load() != 2 {
				t.Fatal("replayed work")
			}
			if mode == "restart" {
				p.Close()
				p = open()
			}
			old, err := currentServer(p).recentTurns(ctx, before.Thread, "notLoaded")
			if err != nil || len(old) != 2 || old[1].ID != before.LastTurn {
				t.Fatal("source thread was truncated", err)
			}
			req.Input = "follow"
			changed := req
			changed.Instructions = "changed"
			if _, err := p.Run(ctx, changed, h); !errors.Is(err, provider.ErrConfigChanged) {
				t.Fatal("fork accepted changed instructions", err)
			}
			result, err := p.Run(ctx, req, h)
			if err != nil || result.Text != "done" || requests.Load() != 6 || tools.Load() != 3 {
				t.Fatal("followup", result, err)
			}
			checkUsage(t, result.Usage, 290, 145, 10)
		})
	}
}

func TestRollbackAfterRestore(t *testing.T) {
	ctx := t.Context()
	req := request("seed")
	req.Input = ""
	var requests atomic.Int32
	p := fixture(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
		requests.Add(1)
		emit(w, 100, call("stop"))
	})
	history := []provider.Item{provider.UserMessage{Text: "old"}, provider.AssistantMessage{Text: "saved"}}
	if err := p.Restore(ctx, req, history); err != nil {
		t.Fatal(err)
	}
	h := provider.Handlers{OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
		return provider.ToolResult{}, errors.New("stop")
	}}
	req.Input = "next"
	if _, err := p.Run(ctx, req, h); !errors.Is(err, ErrSessionLost) {
		t.Fatal(err)
	}
	report, err := p.InspectRecovery(ctx, req.SessionID)
	if err != nil || report.CanRollback || !report.CanRestore {
		t.Fatal(report, err)
	}
	if err := p.Rollback(ctx, req.AccountID, req.SessionID); !errors.Is(err, ErrSessionLost) {
		t.Fatal("discarded injected history", err)
	}
	if _, err := p.Run(ctx, req, h); !errors.Is(err, ErrSessionLost) {
		t.Fatal("unsafe retry", err)
	}
	req.Input = ""
	if err := p.Restore(ctx, req, history); err != nil || requests.Load() != 1 {
		t.Fatal("restore after blocked rollback", err)
	}
}
