package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
	"github.com/acentricai/projects/core/internal/provider/internal/turn"
)

func TestFirstTurnNativeIdentity(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	s, err := Open(ctx, home, filepath.Join(home, "sessions"), "a", provider.RuntimeOptions{}, func(context.Context) (string, error) { return "owner", nil })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	req := provider.Request{AccountID: "a", SessionID: "s", Model: "model", Input: "private"}
	b, err := turn.New(req, provider.Handlers{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Run(ctx, req, b, func(_ context.Context, prior Checkpoint, begin *Begin) (Checkpoint, provider.Result, error) {
		if err := begin.Start("native", "prompt"); err != nil {
			t.Fatal(err)
		}
		disk, err := load(s.path("s"))
		if err != nil || disk.Session != "native" || disk.PromptID != "prompt" || !disk.Pending || disk.Interrupted == nil || disk.Interrupted.RunID != b.RunID() {
			t.Fatal("missing identity before dispatch", disk, err)
		}
		return prior, provider.Result{}, context.Canceled
	})
	if !errors.Is(err, provider.ErrSessionLost) || !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	before, err := s.SessionStatus(ctx, "s")
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Inspect(ctx, "s", func(ctx context.Context, native Checkpoint, record checkpoint.Record, report *provider.RecoveryReport) (string, error) {
		if native.Session != "native" || record.PromptID != "prompt" || report.RunID != b.RunID() {
			t.Fatal(native, record, report)
		}
		active, err := s.SessionStatus(ctx, "s")
		if err != nil || active.State != provider.SessionRecovering || s.Stats().ActiveRuns != 1 {
			t.Fatal(active, err)
		}
		if err := s.Rollback(ctx, "a", "s", nil); !errors.Is(err, provider.ErrSessionBusy) {
			t.Fatal("overlapping rollback", err)
		}
		return "", provider.ErrWorkerLost
	})
	if !errors.Is(err, provider.ErrWorkerLost) {
		t.Fatal(err)
	}
	after, err := s.SessionStatus(ctx, "s")
	if err != nil || !reflect.DeepEqual(before, after) || s.Stats().ActiveRuns != 0 {
		t.Fatal("failed inspection changed state", after, err)
	}
	if err := s.Rollback(ctx, "a", "s", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionStatus(ctx, "s"); !errors.Is(err, provider.ErrSessionNotFound) {
		t.Fatal(err)
	}
}

func TestLegacyBindings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy")
	for _, raw := range []string{
		`{"Session":"native","Last":"message","Config":"hash","Pending":false}`,
		`{"Session":"","Last":"","Config":"hash","Pending":true}`,
	} {
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if b, err := load(path); err != nil || b.LastCommitted != nil || b.Interrupted != nil {
			t.Fatal(b, err)
		}
	}
}

func TestHandoffInspectDigest(t *testing.T) {
	const prefix = "historical data 🛠\n"
	const input = "fresh\nCurrent user request:\nunchanged"
	b := binding{Checkpoint: Checkpoint{Session: "native"}, Config: "config", Handoff: &textHandoff{Version: 1, Offset: len(prefix), PromptDigest: Digest(prefix + input)}}
	b.Begin("attempt", time.Now(), "prompt")
	for _, text := range []string{prefix + input, "wrong " + prefix + input, prefix + input + " altered", input} {
		report, _, err := b.inspect(t.Context(), func(_ context.Context, _ Checkpoint, _ checkpoint.Record, report *provider.RecoveryReport) (string, error) {
			report.Items = []provider.Item{provider.UserMessage{Text: text}, provider.AssistantMessage{Text: "answer"}}
			report.NativeState = provider.NativeRunCompleted
			report.CanAdopt = true
			report.ItemsPartial = false
			return "last", nil
		})
		if err != nil || !report.CanRollback || report.RunID != "attempt" {
			t.Fatal(report, err)
		}
		if text == prefix+input {
			if !report.CanAdopt || report.Items[0] != (provider.UserMessage{Text: input}) || report.EvidenceID == "" {
				t.Fatal(report)
			}
		} else if report.CanAdopt || len(report.Items) > 0 || report.EvidenceID != "" || report.NativeState != provider.NativeRunUnknown {
			t.Fatal("published unverified history", report)
		}
	}
}
