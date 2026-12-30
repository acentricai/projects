//go:build e2e

package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
)

func TestSessionSettings(t *testing.T) {
	var calls atomic.Int32
	ctx := t.Context()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			http.NotFound(w, r)
			return
		}
		var m obj
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			t.Error(err)
			return
		}
		i := calls.Add(1)
		raw := fmt.Sprint(m["input"])
		if !strings.Contains(raw, "name:lookup") || strings.Contains(raw, "name:shell") {
			t.Errorf("tool isolation %d", i)
		}
		if i > 6 {
			t.Error("unexpected extra inference")
			w.WriteHeader(400)
			return
		}
		want := []string{"low", "low", "high", "high", "disabled", "low"}[i-1]
		if m["reasoning"].(map[string]any)["effort"] != want || (m["service_tier"] == "priority") != (i == 3) {
			t.Errorf("step %d: %v %v", i, m["reasoning"], m["service_tier"])
		}
		if strings.Contains(raw, "updated rules") != (i >= 4) || (m["text"].(map[string]any)["verbosity"] == "high") != (i >= 4) {
			t.Errorf("step %d: instructions/verbosity %v %s", i, m["text"], raw)
		}
		if i >= 3 && !strings.Contains(raw, "label-read") {
			t.Errorf("history lost on step %d", i)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if i == 1 {
			emit(w, 200, call("read"))
		} else {
			emit(w, 300, message("done"))
		}
	}))
	defer api.Close()
	o := Options{Profile: provider.Profile{Home: t.TempDir()}}
	p := openFixture(t, o, api.URL)
	r := request("managed")
	s, err := p.CreateSession(ctx, provider.SessionConfig{ID: r.SessionID, Model: r.Model, Instructions: r.Instructions, Tools: r.Tools})
	if err != nil {
		t.Fatal(err)
	}
	h := provider.Handlers{OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
		if err := s.UpdateInstructions(ctx, "bad"); !errors.Is(err, provider.ErrSessionBusy) {
			return provider.ToolResult{}, fmt.Errorf("busy: %v", err)
		}
		if err := s.UpdateSettings(ctx, provider.SettingsPatch{Speed: provider.SpeedFast, Reasoning: provider.ReasoningHigh}); err != nil {
			return provider.ToolResult{}, err
		}
		status, err := s.Status(ctx)
		if err != nil || status.ActiveRevision != 1 {
			return provider.ToolResult{}, errors.New("active revision changed")
		}
		return provider.ToolResult{Text: "label-read"}, nil
	}}
	run := func() {
		t.Helper()
		before, err := s.Config(ctx)
		if err != nil {
			t.Fatal(err)
		}
		result, err := s.Run(ctx, provider.RunRequest{Input: "go"}, h)
		if err != nil {
			t.Fatal(err)
		}
		e := result.EffectiveSettings
		want := before.Settings.Reasoning
		if want == "" && !before.Settings.Persistent {
			want = provider.ReasoningLow
		}
		if result.ConfigRevision != before.Revision || result.Settings != before.Settings || e == nil || e.Persistent == nil || *e.Persistent != before.Settings.Persistent || e.Reasoning != want || e.Speed != "" || e.Verbosity != "" {
			t.Fatalf("revision %d requested %+v, observed %+v", result.ConfigRevision, result.Settings, e)
		}
		*e.Persistent = !*e.Persistent
		st, err := s.Status(ctx)
		if err != nil || st.LastCommitted.EffectiveSettings == nil || *st.LastCommitted.EffectiveSettings.Persistent != before.Settings.Persistent {
			t.Fatal("aliased or missing receipt", err)
		}
	}
	run()
	state, err := s.Status(ctx)
	if err != nil || state.LastCommitted.ConfigRevision != 1 || state.LastCommitted.Settings.Speed != "" {
		t.Fatal(state, err)
	}
	run()
	if err := s.UpdateInstructions(ctx, "updated rules"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateSettings(ctx, provider.SettingsPatch{Verbosity: provider.VerbosityHigh, Speed: provider.SpeedStandard}); err != nil {
		t.Fatal(err)
	}
	run()
	if err := s.UpdateSettings(ctx, provider.SettingsPatch{Persistent: new(true)}); err != nil {
		t.Fatal(err)
	}
	p.Close()
	p = openFixture(t, o, api.URL)
	s, err = p.OpenSession(ctx, r.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	run()
	if err := s.UpdateSettings(ctx, provider.SettingsPatch{Reasoning: provider.ReasoningDefault}); err != nil {
		t.Fatal(err)
	}
	run()
	if calls.Load() != 6 {
		t.Fatal(calls.Load())
	}

}

func TestSessionRecoveryAndReturn(t *testing.T) {
	var calls atomic.Int32
	opts := Options{Profile: provider.Profile{Home: t.TempDir()}}
	url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
		switch calls.Add(1) {
		case 1:
			emit(w, 1100, message("first"))
		case 2:
			emit(w, 1200, message("discarded"))
		case 3:
			if in.ServiceTier == "priority" || in.Reasoning.Effort == "disabled" {
				t.Errorf("premium settings leaked to compaction: %s %s", in.ServiceTier, in.Reasoning.Effort)
			}
			emit(w, 180, message("summary-label"))
		case 4:
			if in.ServiceTier != "priority" || in.Reasoning.Effort != "disabled" {
				t.Errorf("missing saved settings after return: %s %s", in.ServiceTier, in.Reasoning.Effort)
			}
			raw := fmt.Sprint(in.Input)
			if !strings.Contains(raw, "summary-label") || strings.Contains(raw, "discarded") || !strings.Contains(raw, "new instructions") {
				t.Error("unexpected context", raw)
			}
			emit(w, 120, message("final"))
		default:
			t.Error("extra call")
			w.WriteHeader(400)
		}
	})
	p := openFixture(t, opts, url)
	ctx := t.Context()
	s, err := p.CreateSession(ctx, provider.SessionConfig{ID: "return", Model: "gpt-6.3-astra", Instructions: "original"})
	if err != nil {
		t.Fatal(err)
	}
	r := provider.RunRequest{RunID: "one", Input: "initial"}
	events := []provider.Event{{RunID: r.RunID, Item: provider.UserMessage{Text: r.Input}}}
	out, err := s.Run(ctx, r, provider.Handlers{OnEvent: func(_ context.Context, e provider.Event) error { events = append(events, e); return nil }})
	if err != nil {
		t.Fatal(err)
	}
	history := provider.History{Turns: []provider.HistoryTurn{{Events: events, FinalSequence: out.FinalSequence}}}
	r = provider.RunRequest{RunID: "two", Input: "next"}
	r.Handoff, err = s.PrepareReturn(ctx, r, history, provider.HandoffOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateInstructions(ctx, "new instructions"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Run(ctx, r, provider.Handlers{}); !errors.Is(err, provider.ErrHandoffMismatch) {
		t.Fatal(err)
	}
	r.Handoff = nil
	refused := errors.New("stop")
	_, err = s.Run(ctx, r, provider.Handlers{OnEvent: func(context.Context, provider.Event) error { return refused }})
	if !errors.Is(err, refused) || !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal(err)
	}
	p.Close()
	p = openFixture(t, opts, url)
	s, err = p.OpenSession(ctx, "return")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateCompaction(ctx, provider.CompactionSettings{CodexAutoCompactAt: 12000}); err != nil {
		t.Fatal(err)
	}
	if err = s.UpdateSettings(ctx, provider.SettingsPatch{Speed: provider.SpeedFast, Persistent: new(true)}); err != nil {
		t.Fatal(err)
	}
	_, err = s.Compact(ctx, "test", func(ctx context.Context, u provider.CompactionUpdate) error {
		if !errors.Is(s.UpdateSettings(ctx, provider.SettingsPatch{Speed: "fast"}), provider.ErrSessionBusy) {
			return errors.New("edit during compact")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r.Handoff, err = s.PrepareReturn(ctx, r, history, provider.HandoffOptions{})
	if err != nil {
		t.Fatal(err)
	}
	out, err = s.Run(ctx, r, provider.Handlers{})
	if err != nil || out.EffectiveSettings == nil || out.EffectiveSettings.Persistent == nil || !*out.EffectiveSettings.Persistent || out.Text != "final" || out.Context == nil || out.Context.AutoCompactAt == nil || *out.Context.AutoCompactAt != 12000 {
		t.Fatal(out, err)
	}
}

func TestSteerKeepsRequestedSettings(t *testing.T) {
	ctx := t.Context()
	var n atomic.Int32
	p := fixture(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
		i := int(n.Add(1))
		if i <= 2 && (in.Reasoning.Effort != "high" || in.ServiceTier != "priority") {
			t.Errorf("settings changed mid-run at %d: %s %s", i, in.Reasoning.Effort, in.ServiceTier)
		}
		if i == 3 && (in.Reasoning.Effort != "low" || in.ServiceTier == "priority") {
			t.Error("next run did not pick up saved settings")
		}
		if i == 1 {
			emit(w, 110, call("read"))
			return
		}
		emit(w, 120, message("done"))
	})
	r := request("managed-steer")
	prefs := provider.Settings{Speed: "fast", Reasoning: "high"}
	s, err := p.CreateSession(ctx, provider.SessionConfig{ID: r.SessionID, Model: r.Model, Tools: r.Tools, Instructions: r.Instructions, Settings: prefs})
	if err != nil {
		t.Fatal(err)
	}
	h := provider.Handlers{OnToolCall: func(ctx context.Context, _ provider.ToolCall) (provider.ToolResult, error) {
		if err := s.UpdateSettings(ctx, provider.SettingsPatch{Speed: provider.SpeedStandard, Reasoning: "low"}); err != nil {
			return provider.ToolResult{}, err
		}
		st, err := s.Status(ctx)
		if err != nil || st.RunRef == nil {
			return provider.ToolResult{}, errors.New("no run ref")
		}
		_, err = s.Steer(ctx, provider.SteerRequest{Run: *st.RunRef, MessageID: "edit", Text: "new instruction"})
		return provider.ToolResult{Text: "ok"}, err
	}}
	out, err := s.Run(ctx, provider.RunRequest{Input: "first"}, h)
	if err != nil || out.Settings != prefs || out.EffectiveSettings == nil || out.EffectiveSettings.Reasoning != "high" {
		t.Fatal(out, err)
	}
	out, err = s.Run(ctx, provider.RunRequest{Input: "next"}, h)
	if err != nil || out.Settings.Reasoning != "low" || out.EffectiveSettings == nil || out.EffectiveSettings.Reasoning != "low" || n.Load() != 3 {
		t.Fatal(out, err, n.Load())
	}
}

func TestSessionImages(t *testing.T) {
	ctx := t.Context()
	req := provider.RunRequest{RunID: "one", Input: "compare", Images: []provider.Image{testkit.Swatches(false), testkit.Swatches(true)}}
	p := fixture(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
		// A text-only follow-up retains the original two images exactly once.
		checkImages(t, in, req.Images)
		emit(w, 120, message("answer"))
	})
	s, err := p.CreateSession(ctx, provider.SessionConfig{ID: "images", Model: request("images").Model})
	if err != nil {
		t.Fatal(err)
	}
	events := []provider.Event{{RunID: req.RunID, Item: req.UserMessage()}}
	result, err := s.Run(ctx, req, provider.Handlers{OnEvent: func(_ context.Context, e provider.Event) error { events = append(events, e); return nil }})
	if err != nil {
		t.Fatal(err)
	}
	history := provider.History{Turns: []provider.HistoryTurn{{Events: events, FinalSequence: result.FinalSequence}}}
	next := provider.RunRequest{RunID: "two", Input: "review"}
	plan, err := s.PrepareReturn(ctx, next, history, provider.HandoffOptions{})
	if err != nil || plan.Report().ReusedTurns != 1 {
		t.Fatal("matching native prefix", err)
	}
	events[0].Item = provider.UserMessage{Text: req.Input}
	if _, err := s.PrepareReturn(ctx, next, history, provider.HandoffOptions{}); !errors.Is(err, provider.ErrHistoryDiverged) {
		t.Fatal("lost image identity", err)
	}
	next.Handoff = plan
	if _, err := s.Run(ctx, next, provider.Handlers{}); err != nil {
		t.Fatal(err)
	}
}
