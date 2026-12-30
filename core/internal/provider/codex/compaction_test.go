//go:build e2e

package codex

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
)

func TestInvalidCompactionSettings(t *testing.T) {
	p := &Provider{account: "test"}
	r := request("invalid")
	for _, settings := range []provider.CompactionSettings{{CodexAutoCompactAt: -1}, {ClaudeAutoCompactWindow: 150000}} {
		r.Compaction = settings
		if _, err := p.threadParams(r); !errors.Is(err, provider.ErrInvalidRequest) {
			t.Fatal(settings, err)
		}
	}
}

func TestManualCompact(t *testing.T) {
	var calls atomic.Int32
	opts := Options{Profile: provider.Profile{Home: t.TempDir()}}
	url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
		i := calls.Add(1)
		switch i {
		case 1:
			emit(w, 1600, message("first"))
		case 2:
			emit(w, 240, message("summary-label"))
		case 3:
			checkLookupOnly(t, in)
			if !strings.Contains(fmt.Sprint(in.Input), "summary-label") {
				t.Error("missing summary on resume")
			}
			emit(w, 260, call("read"))
		case 4:
			emit(w, 280, message("after"))
		default:
			t.Error("extra inference")
			w.WriteHeader(400)
		}
	})
	p := openFixture(t, opts, url)
	ctx := t.Context()
	r := request("manual")
	r.RunID = "one"
	r.Compaction.CodexAutoCompactAt = 12000
	first := testkit.Record(t, p, r, testkit.Lookup)
	r.Input, r.RunID = "", ""
	req := provider.CompactRequest{Config: r, OperationID: "manual"}
	result, err := p.Compact(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	checkUsage(t, result.Usage, 240, 120, 5)
	if c := result.Context; c == nil || c.Basis != provider.ContextSessionEstimate || c.UsedTokens == 245 || c.AutoCompactAt == nil || *c.AutoCompactAt != 12000 {
		t.Fatal("expected a separate post-compaction estimate", c)
	}
	p.Close()
	p = openFixture(t, opts, url)
	r.Input = "next"
	if _, err := p.PrepareReturn(ctx, r, provider.History{Turns: []provider.HistoryTurn{first}}, provider.HandoffOptions{}); err != nil {
		t.Fatal(err)
	}
	res, err := p.Run(ctx, r, provider.Handlers{OnToolCall: testkit.Lookup})
	if err != nil || res.Text != "after" {
		t.Fatal(res, err)
	}
	checkUsage(t, res.Usage, 540, 270, 10)
}

func TestCompactRecovery(t *testing.T) {
	opts := Options{Profile: provider.Profile{Home: t.TempDir()}}
	url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
		text := fmt.Sprint(in.Input)
		switch {
		case strings.Contains(text, "SUMMARIZE_TAG"):
			emit(w, 240, message("summary-label"))
		case strings.Contains(text, "after switch"):
			checkLookupOnly(t, in)
			if !strings.Contains(text, "summary-label") || !strings.Contains(text, "previous answer") || strings.Contains(text, "interrupt next turn") {
				t.Error("invalid summary or suffix")
			}
			emit(w, 320, message("after"))
		case strings.Contains(text, "interrupt next turn"):
			emit(w, 300, message("interrupted"))
		default:
			emit(w, 100, message("first"))
		}
	})
	r := request("recovery")
	r.RunID = "one"
	r.Compaction.CodexAutoCompactAt = 12000
	testkit.CompactRecovery(t, func() provider.Provider {
		p, err := tryFixture(t, opts, url, "-c", `compact_prompt="SUMMARIZE_TAG"`)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { p.Close() })
		return p
	}, r)
}

func TestCompactCrash(t *testing.T) {
	url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
		text := fmt.Sprint(in.Input)
		if strings.Contains(text, "SUMMARIZE_TAG") {
			emit(w, 120, message("summary-label"))
			return
		}
		if strings.Contains(text, "check-after") != strings.Contains(text, "summary-label") {
			t.Error("wrong resumed position")
		}
		emit(w, 100, message("answer"))
	})
	r := request("crash")
	r.RunID = "one"
	testkit.CompactCrash(t, r, url, func(home, url string) provider.Provider {
		p, err := tryFixture(t, Options{Profile: provider.Profile{Home: home}}, url, "-c", `compact_prompt="SUMMARIZE_TAG"`)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { p.Close() })
		return p
	})
}
