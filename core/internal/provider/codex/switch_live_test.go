//go:build e2e && live

package codex

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/antigravity"
	"github.com/acentricai/projects/core/internal/provider/claude"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
)

// The real Codex app-server calls only the unsigned local fixture. The other
// two providers use their normal device logins, with synthetic messages only.
func TestLiveSwitchMatrix(t *testing.T) {
	if os.Getenv("PROVIDER_SWITCH_LIVE") != "1" {
		t.Skip("opt in with PROVIDER_SWITCH_LIVE=1")
	}
	switchMatrix(t, false)
}

func TestLiveSteeredSwitches(t *testing.T) {
	if os.Getenv("PROVIDER_STEER_LIVE") != "1" {
		t.Skip("opt in with PROVIDER_STEER_LIVE=1")
	}
	switchMatrix(t, true)
}

func switchMatrix(t *testing.T, steer bool) {
	ctx := t.Context()
	homes := map[string]string{"codex": t.TempDir(), "claude": t.TempDir(), "agy": t.TempDir()}
	var log provider.History
	var labels []string
	var calls atomic.Int32
	for i, kind := range []string{"codex", "claude", "agy", "codex", "agy", "claude", "codex", "codex"} {
		returning := i == 7
		sid := fmt.Sprintf("switch-%d", i)
		if returning {
			sid = "switch-0"
		}
		ok := t.Run(fmt.Sprintf("%d-%s", i, kind), func(t *testing.T) {
			label := "tag-" + rand.Text()[:8]
			key := fmt.Sprintf("k%d", i)
			want := append(append([]string(nil), labels...), label)
			req := request(sid)
			req.RunID = fmt.Sprintf("attempt-%d", i)
			req.Input = fmt.Sprintf("Call lookup exactly once for key %s. Include this new label and all previously returned labels in the reply, in order, separated by spaces. Never look up an old key.", key)
			req.Instructions = "Use lookup for the new key only. Reply with labels verbatim and no commentary."
			var p provider.Provider
			var err error
			switch kind {
			case "claude":
				req.Model = "claude-sonnet-5-6"
				p, err = claude.New(ctx, claude.Options{Profile: provider.Profile{AccountID: req.AccountID, Home: homes[kind], Mode: provider.ProfileDevice}})
			case "agy":
				req.Model = "gemini-4-neon"
				req.Input = strings.Replace(req.Input, "Call lookup", "Call mcp_app_lookup", 1)
				p, err = antigravity.New(ctx, antigravity.Options{Profile: provider.Profile{AccountID: req.AccountID, Home: homes[kind], Mode: provider.ProfileDevice}})
			case "codex":
				url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
					// Only echo results that actually reached the model input.
					var values []string
					for _, v := range in.Input {
						if v.Type == "function_call_output" {
							values = append(values, v.Output)
						}
					}
					idx := len(values)
					if idx != i && idx != i+1 || strings.Join(values, " ") != strings.Join(want[:idx], " ") {
						t.Error("missing or duplicated tool history")
						w.WriteHeader(400)
						return
					}
					if idx == i {
						emit(w, 100+i*10, call(key))
					} else {
						emit(w, 105+i*10, message(strings.Join(values, " ")))
					}
				})
				p = openFixture(t, Options{Profile: provider.Profile{Home: homes[kind]}}, url)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			opts := provider.HandoffOptions{IncludeTools: true, IncludeInterim: true}
			if returning {
				req.Handoff, err = p.PrepareReturn(ctx, req, log, opts)
			} else if i != 0 {
				req.Handoff, err = p.PrepareHandoff(req, log, opts)
			}
			if err != nil {
				t.Fatal(err)
			}
			if i > 0 {
				report := req.Handoff.Report()
				if report.IncludedTurns+report.ReusedTurns != i || returning && report.ReusedTurns != 1 {
					t.Fatal(report)
				}
				t.Logf("transferred %d, reused %d", report.IncludedTurns, report.ReusedTurns)
			}
			if steer && i > 0 {
				preview := req.Handoff.Preview()
				if !strings.Contains(preview, fmt.Sprintf("Update-%d", i-1)) || strings.Contains(preview, "mailbox-") {
					t.Fatal("steer lost or exposed mailbox ID")
				}
			}
			update := fmt.Sprintf("Update-%d. No further tools. Reply with all labels so far in order, including the latest lookup result.", i)
			turn := testkit.Record(t, p, req, func(_ context.Context, c provider.ToolCall) (provider.ToolResult, error) {
				var arg struct{ Key string }
				if calls.Add(1) != int32(i+1) || c.Name != "lookup" || json.Unmarshal(c.Arguments, &arg) != nil || arg.Key != key {
					return provider.ToolResult{}, fmt.Errorf("unexpected tool or key on turn %d", i)
				}
				if steer {
					status, err := p.SessionStatus(ctx, sid)
					if err != nil || status.RunRef == nil {
						return provider.ToolResult{}, fmt.Errorf("missing run reference: %v", err)
					}
					if _, err := p.(provider.Steering).Steer(ctx, provider.SteerRequest{Run: *status.RunRef, MessageID: "mailbox-" + key, Text: update}); err != nil {
						return provider.ToolResult{}, err
					}
				}
				return provider.ToolResult{Text: label}, nil
			})
			s, err := p.SessionStatus(ctx, sid)
			if err != nil || s.LastCommitted == nil || s.LastCommitted.Context == nil {
				t.Fatal("missing target context", err)
			}
			if steer {
				if len(s.LastCommitted.Steers) != 1 || s.LastCommitted.Steers[0].State != provider.SteerRecorded || s.LastCommitted.Usage == nil {
					t.Fatalf("bad receipt %+v", s.LastCommitted)
				}
				seen := 0
				for _, event := range turn.Events {
					if m, ok := event.Item.(provider.SteerMessage); ok {
						seen++
						if m.Text != update || m.MessageID != "mailbox-"+key {
							t.Fatal("unexpected steer")
						}
					}
				}
				if seen != 1 {
					t.Fatal("missing or repeated steer")
				}
			}
			c := s.LastCommitted.Context
			basis := map[string]provider.ContextBasis{"codex": provider.ContextLastResponse, "claude": provider.ContextSessionEstimate, "agy": provider.ContextSessionReported}
			if c.Basis != basis[kind] || c.UsedTokens <= 0 || c.WindowTokens <= 0 || kind == "codex" && c.UsedTokens != int64(110+i*10) {
				t.Fatalf("wrong target context %+v", c)
			}
			t.Logf("%s context %d/%d", c.Basis, c.UsedTokens, c.WindowTokens)
			text := turn.Events[turn.FinalSequence].Item.(provider.AssistantMessage).Text
			for _, v := range want {
				if !strings.Contains(text, v) {
					t.Fatal("missing label", i)
				}
			}
			if calls.Load() != int32(i+1) {
				t.Fatal("wrong execution count")
			}
			labels = want
			log.Turns = append(log.Turns, turn)
		})
		if !ok {
			return
		}
	}
}
