package adaptertest

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
)

// Each recovery starts with an application killed during the original
// commit, then loses two more processes on opposite sides of the rename.
func recoveryCrashes(t *testing.T, r adapter.Request, home, mode, stage string, calls func() int32, open func() Provider, kill func(string)) {
	t.Helper()
	ctx := t.Context()
	kill(stage)
	var point crashPoint
	raw, err := os.ReadFile(filepath.Join(home, "point"))
	if err != nil || json.Unmarshal(raw, &point) != nil || point.Stage != stage || point.Sequence == 0 {
		t.Fatal("missing original crash point", err)
	}
	var pending provider.SessionStatus
	var report provider.RecoveryReport
	for _, phase := range []string{"before", "after"} {
		p := open()
		s, err := p.SessionStatus(ctx, r.SessionID)
		if err != nil || s.State != provider.SessionRecoveryRequired || s.Interrupted == nil || s.Interrupted.RunID != point.RunID || s.LastCommitted == nil || s.LastCommitted.RunID != "baseline" {
			t.Fatal("lost pending attempt", s, err)
		}
		got, err := p.InspectRecovery(ctx, r.SessionID)
		if err != nil || !got.CanRollback || got.RunID != point.RunID {
			t.Fatal("missing evidence", got, err)
		}
		if phase == "before" {
			pending, report = s, got
			if mode == "adopt" {
				if !got.CanAdopt || got.EvidenceID == "" || got.NativeState != provider.NativeRunCompleted || len(got.Items) != 4 || got.Items[0] != (provider.UserMessage{Text: "run"}) || got.Items[3] != (provider.AssistantMessage{Text: "answer"}) {
					t.Fatal("expected completed native history", got)
				}
				// The application saves its acknowledgment before calling Adopt.
				ack := provider.Adoption{RunID: got.RunID, EvidenceID: got.EvidenceID, FinalSequence: point.Sequence, Reconciled: true}
				data, err := json.Marshal(ack)
				if err != nil || os.WriteFile(filepath.Join(home, "ack"), data, 0600) != nil {
					t.Fatal("failed to save acknowledgment")
				}
			}
		} else if !reflect.DeepEqual(pending, s) || !reflect.DeepEqual(report, got) {
			t.Fatal("unpublished recovery changed state", got)
		}
		if _, err := p.Run(ctx, r, noTools()); !errors.Is(err, provider.ErrSessionLost) {
			t.Fatal("unsafe continuation", err)
		}
		if err := p.Close(); err != nil {
			t.Fatal(err)
		}
		kill(mode + "/" + phase)
		if marker, err := os.ReadFile(filepath.Join(home, "killed")); err != nil || string(marker) != `"`+mode+"/"+phase+`"` {
			t.Fatal("missed recovery crash point", err)
		}
	}

	var receipt provider.SessionStatus
	for restart := range 3 {
		p := open()
		s, err := p.SessionStatus(ctx, r.SessionID)
		if err != nil || s.State != provider.SessionIdle || s.Interrupted != nil {
			t.Fatal("failed publication", s, err)
		}
		switch mode {
		case "adopt":
			c := s.LastCommitted
			if c == nil || !c.Adopted || c.RunID != point.RunID || c.FinalSequence != point.Sequence || c.Usage != nil {
				t.Fatal("bad adoption receipt", c)
			}
		case "rollback":
			if !reflect.DeepEqual(s.LastCommitted, pending.LastCommitted) {
				t.Fatal("lost earlier receipt", s)
			}
		}
		if restart > 0 && !reflect.DeepEqual(s, receipt) {
			t.Fatal("receipt changed after restart")
		}
		receipt = s
		if _, err := p.InspectRecovery(ctx, r.SessionID); !errors.Is(err, provider.ErrNoRecoveryRequired) {
			t.Fatal("unexpected pending state", err)
		}
		if err := p.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if calls != nil && calls() != 3 {
		t.Fatal("recovery repeated inference", calls())
	}
	p := open()
	defer p.Close()
	r.Input, r.RunID = "resume", "continued"
	if _, err := p.Run(ctx, r, noTools()); err != nil {
		t.Fatal("followup", err)
	}
	if calls != nil && calls() != 4 {
		t.Fatal("unexpected followup count", calls())
	}
	if data, err := os.ReadFile(filepath.Join(home, "effect")); err != nil || string(data) != "once" {
		t.Fatal("effect missing or repeated", err)
	}
}

func interruptRecovery(t *testing.T, p Provider, r adapter.Request, home, mode, when string) {
	ctx := t.Context()
	var ack provider.Adoption
	if raw, err := os.ReadFile(filepath.Join(home, "ack")); mode == "adopt" && (err != nil || json.Unmarshal(raw, &ack) != nil) {
		t.Fatal("ack missing")
	}
	stop := map[string]string{"before": beforePublish, "after": afterPublish}[when]
	save(home, "killed", mode+"/"+when)
	faulttest.StopAt(stop)
	var err error
	switch mode {
	case "rollback":
		err = p.Rollback(ctx, r.SessionID)
	case "adopt":
		_, err = p.Adopt(ctx, r.SessionID, ack)
	}
	t.Fatal("missed recovery crash", mode, when, err)
}

// publicationCrashes stops the process on both sides of each rename that a turn
// makes: its marker before the prompt is sent, and its commit.
func publicationCrashes(t *testing.T, req adapter.Request, endpoint func(*testing.T, bool) (string, func() int32), open func(*testing.T, string, string) Provider, kill func(*testing.T, context.Context, string, string, string), canAdopt bool) {
	for _, stage := range []string{"marker-before", "marker-after", "commit-before", "commit-after"} {
		t.Run(stage, func(t *testing.T) {
			ctx := t.Context()
			home := t.TempDir()
			url, calls := endpoint(t, true)
			kill(t, ctx, home, url, "publish/"+stage)
			p := open(t, home, url)
			defer p.Close()
			r := req
			before := calls()
			if sent := before != 0; sent != strings.HasPrefix(stage, "commit") {
				t.Fatal("model requests before the stop", before)
			}
			s, err := p.SessionStatus(ctx, r.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			switch stage {
			case "marker-before":
				if s.State != provider.SessionIdle || s.LastCommitted != nil {
					t.Fatal("remembered a turn that never started", s)
				}
			case "commit-after":
				if s.State != provider.SessionIdle || s.LastCommitted == nil || s.LastCommitted.RunID != "app-selected" || s.LastCommitted.Usage == nil {
					t.Fatal("lost a committed turn", s)
				}
			default:
				if s.State != provider.SessionRecoveryRequired || s.Interrupted == nil || s.Interrupted.RunID != "app-selected" || s.LastCommitted != nil {
					t.Fatal("lost an interrupted turn", s)
				}
				report, err := p.InspectRecovery(ctx, r.SessionID)
				if err != nil || !report.CanRollback || report.CanAdopt != (canAdopt && stage == "commit-before") {
					t.Fatal("wrong evidence", report, err)
				}
				if err := p.Rollback(ctx, r.SessionID); err != nil {
					t.Fatal(err)
				}
			}
			if calls() != before {
				t.Fatal("recovery sent a prompt")
			}
			r.Input, r.RunID = "resume", "followup"
			if _, err := p.Run(ctx, r, provider.Handlers{OnToolCall: Lookup}); err != nil {
				t.Fatal("followup", err)
			}
		})
	}
}

func interruptPublication(t *testing.T, p Provider, r adapter.Request, home, stage string) {
	write, when, _ := strings.Cut(stage, "-")
	stop := map[string]string{"before": beforePublish, "after": afterPublish}[when]
	// The session exists before the turn, as it does in Core.
	if _, err := p.CreateSession(t.Context(), provider.SessionConfig{ID: r.SessionID, Model: r.Model, Instructions: r.Instructions, Tools: r.Tools}); err != nil {
		t.Fatal(err)
	}
	r.Input, r.RunID = "run", "app-selected"
	if write == "marker" {
		faulttest.StopAt(stop)
	}
	_, err := p.Run(t.Context(), r, provider.Handlers{OnToolCall: Lookup, OnEvent: func(_ context.Context, e provider.Event) error {
		if m, ok := e.Item.(provider.AssistantMessage); ok && m.Text == "answer" {
			faulttest.StopAt(stop)
		}
		return nil
	}})
	t.Fatal("missed publication", stage, err)
}
