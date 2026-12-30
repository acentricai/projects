package codex

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
	"github.com/acentricai/projects/core/internal/provider/internal/turn"
)

func TestHandoffInspection(t *testing.T) {
	home := t.TempDir()
	var n atomic.Int32
	url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
		checkLookupOnly(t, in)
		i := n.Add(1)
		// Imported history survives adoption and later restarts exactly once.
		var questions, answers, calls, results int
		origins := map[string]bool{}
		for _, item := range in.Input {
			for _, block := range item.Content {
				if block.Text == "previous question" && item.Role == "user" {
					questions++
				}
				if block.Text == "previous answer" && item.Role == "assistant" {
					answers++
				}
			}
			if item.Name == "retired" {
				calls++
				if origins[item.CallID] {
					t.Error("duplicate historical id")
				}
				origins[item.CallID] = true
			}
			if item.Output == "earlier result" || item.Output == "Tool error: missing" {
				if !origins[item.CallID] {
					t.Error("wrong historical call id")
				}
				results++
			}
		}
		if questions != 2 || answers != 2 || calls != 4 || results != 4 {
			t.Errorf("wrong history %d %d %d %d", questions, answers, calls, results)
		}
		if i == 1 {
			emit(w, 100, call("sample"))
			return
		}
		emit(w, 120+int(i), message("answer"))
	})
	open := func() adaptertest.Provider {
		return openFixture(t, Options{Profile: provider.Profile{Home: home}}, url)
	}
	p := open()
	req := request("inspect")
	req.Handoff = adaptertest.Prepare(t, p, req)
	if n.Load() != 0 || req.Handoff.Report().Format != provider.HandoffNative || !json.Valid([]byte(req.Handoff.Preview())) || !strings.Contains(req.Handoff.Preview(), "earlier summary") {
		t.Fatal("bad native plan")
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	adaptertest.CompletedInspection(t, open, req, filepath.Join(home, ".core", "sessions.json"), n.Load)
}

func TestHandoffRollback(t *testing.T) {
	home := t.TempDir()
	url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, in inference) { emit(w, 100, message("answer")) })
	adaptertest.HandoffRollback(t, func() adaptertest.Provider {
		return openFixture(t, Options{Profile: provider.Profile{Home: home}}, url)
	}, request("switch"))
}

// Stop between native injection and turn/start. No inference can have been
// made, but the durable pending marker must still prevent a second injection.
func TestHandoffInterruptedImport(t *testing.T) {
	home := t.TempDir()
	var requests atomic.Int32
	url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
		requests.Add(1)
		emit(w, 100, message("answer"))
	})
	ctx := t.Context()
	p := openFixture(t, Options{Profile: provider.Profile{Home: home}}, url)
	r := request("import")
	r.Handoff = adaptertest.Prepare(t, p, r)
	h := provider.Handlers{OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
		t.Error("old tool")
		return provider.ToolResult{}, context.Canceled
	}}
	r.ConfigRevision = 1
	b, err := turn.New(r, h)
	if err != nil {
		t.Fatal(err)
	}
	err = p.withSession(ctx, r, b, func(ctx context.Context, s *session, _ *binding) (provider.Result, error) {
		if err := s.inject(ctx, json.RawMessage(r.Handoff.Preview())); err != nil {
			return provider.Result{}, err
		}
		return provider.Result{}, context.Canceled
	})
	if !errors.Is(err, context.Canceled) || !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p = openFixture(t, Options{Profile: provider.Profile{Home: home}}, url)
	if _, err := p.Run(ctx, r, h); !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal("resubmitted import", err)
	}
	report, err := p.InspectRecovery(ctx, r.SessionID)
	if err != nil || !report.CanRollback || report.CanAdopt || len(report.Items) > 0 || report.RunID != b.RunID() {
		t.Fatal(report, err)
	}
	if err := p.Rollback(ctx, r.SessionID); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 0 {
		t.Fatal("unexpected inference")
	}
	if _, err := p.Run(ctx, r, h); err != nil || requests.Load() != 1 {
		t.Fatal("clean retry", err)
	}
}

func TestReturn(t *testing.T) {
	home := t.TempDir()
	var n atomic.Int32
	url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
		checkLookupOnly(t, in)
		i := n.Add(1)
		var local, foreign int
		for _, item := range in.Input {
			for _, block := range item.Content {
				switch block.Text {
				case "first local question":
					local++
				case "previous question":
					foreign++
				}
			}
		}
		if local != 1 || i == 1 && foreign != 0 || i > 1 && foreign != 1 {
			t.Errorf("request %d local %d foreign %d", i, local, foreign)
		}
		emit(w, 100+int(i), message("answer"))
	})
	adaptertest.Return(t, func() adaptertest.Provider {
		return openFixture(t, Options{Profile: provider.Profile{Home: home}}, url)
	}, request("return"))
}
