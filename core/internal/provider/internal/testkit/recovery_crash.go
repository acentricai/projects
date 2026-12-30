//go:build e2e

package testkit

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
)

// Each recovery starts with an application killed during the original
// commit, then loses two more processes on opposite sides of the rename.
func recoveryCrashes(t *testing.T, r provider.Request, home, mode, stage string, calls func() int32, open func() provider.Provider, kill func(string)) {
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
		if marker, err := os.ReadFile(filepath.Join(home, "killed")); err != nil || string(marker) != mode+"/"+phase {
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
		case "restore":
			if s.LastCommitted != nil {
				t.Fatal("fabricated receipt")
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

func interruptRecovery(t *testing.T, p provider.Provider, r provider.Request, home, mode, when string) {
	ctx := t.Context()
	checkpoint.OnPublicationForTest(func(stage string) {
		if stage != when {
			return
		}
		if err := os.WriteFile(filepath.Join(home, "killed"), []byte(mode+"/"+stage), 0600); err != nil {
			panic(err)
		}
		killCrashChild()
	})
	var err error
	switch mode {
	case "rollback":
		err = p.Rollback(ctx, r.AccountID, r.SessionID)
	case "restore":
		r.Input = ""
		err = p.(provider.RestoreProvider).Restore(ctx, r, []provider.Item{provider.UserMessage{Text: "settled"}, provider.AssistantMessage{Text: "baseline"}})
	case "adopt":
		var ack provider.Adoption
		raw, e := os.ReadFile(filepath.Join(home, "ack"))
		if e != nil || json.Unmarshal(raw, &ack) != nil {
			t.Fatal("ack missing")
		}
		_, err = p.Adopt(ctx, r.AccountID, r.SessionID, ack)
	}
	t.Fatal("missed recovery crash", mode, when, err)
}
