//go:build e2e

package testkit

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"syscall"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
)

// CompactRecovery exercises staging failures, restart, explicit rollback,
// a compacted rollback anchor and a later return with a missing suffix.
func CompactRecovery(t *testing.T, open func() provider.Provider, r provider.Request) {
	ctx := t.Context()
	p := open()
	first := Record(t, p, r, Lookup)
	baseline, err := p.SessionStatus(ctx, r.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	request := r
	request.RunID, request.Input = "", ""
	req := provider.CompactRequest{Config: request, OperationID: "maintain"}
	bad := req
	bad.Config.Compaction = provider.CompactionSettings{}
	if _, err := p.(provider.Compactor).Compact(ctx, bad); !errors.Is(err, provider.ErrConfigChanged) {
		t.Fatal("changed config", err)
	}
	changed := r
	changed.Compaction = bad.Config.Compaction
	if _, err := p.Run(ctx, changed, provider.Handlers{OnToolCall: Lookup}); !errors.Is(err, provider.ErrConfigChanged) {
		t.Fatal("changed run config", err)
	}
	if _, err := p.PrepareReturn(ctx, changed, provider.History{Turns: []provider.HistoryTurn{first}}, provider.HandoffOptions{}); !errors.Is(err, provider.ErrConfigChanged) {
		t.Fatal("changed return config", err)
	}
	bad.Config = r
	if _, err := p.(provider.Compactor).Compact(ctx, bad); !errors.Is(err, provider.ErrInvalidRequest) {
		t.Fatal("accepted user input", err)
	}
	refused := errors.New("injected failure")
	for _, stop := range []provider.CompactionStage{provider.CompactionStarted, provider.CompactionCompleted} {
		req.OnCompaction = func(ctx context.Context, u provider.CompactionUpdate) error {
			s, err := p.SessionStatus(ctx, r.SessionID)
			if err != nil || s.State != provider.SessionCompacting || s.Compaction == nil || s.Compaction.OperationID != req.OperationID || s.RunRef != nil || !reflect.DeepEqual(s.LastCommitted, baseline.LastCommitted) {
				return errors.New("invalid status")
			}
			if _, err := p.Run(ctx, r, provider.Handlers{OnToolCall: Lookup}); !errors.Is(err, provider.ErrSessionBusy) {
				return errors.New("overlapping run admitted")
			}
			if _, err := p.(provider.Compactor).Compact(ctx, req); !errors.Is(err, provider.ErrSessionBusy) {
				return errors.New("overlapping compact admitted")
			}
			if u.Stage == stop {
				return refused
			}
			return nil
		}
		result, err := p.(provider.Compactor).Compact(ctx, req)
		if !errors.Is(err, refused) || !errors.Is(err, provider.ErrSessionLost) || result != (provider.CompactResult{}) {
			t.Fatal(stop, result, err)
		}
		p.Close()
		p = open()
		s, err := p.SessionStatus(ctx, r.SessionID)
		if err != nil || s.State != provider.SessionRecoveryRequired || s.Compaction == nil || s.Interrupted != nil || !reflect.DeepEqual(s.LastCommitted, baseline.LastCommitted) {
			t.Fatal(s, err)
		}
		report, err := p.InspectRecovery(ctx, r.SessionID)
		if err != nil || report.CanAdopt || !report.CanRollback || !reflect.DeepEqual(report.Compaction, s.Compaction) {
			t.Fatal(report, err)
		}
		if _, err := p.Run(ctx, r, provider.Handlers{OnToolCall: Lookup}); !errors.Is(err, provider.ErrSessionLost) {
			t.Fatal(err)
		}
		if err := p.Rollback(ctx, r.AccountID, r.SessionID); err != nil {
			t.Fatal(err)
		}
		if current, err := p.SessionStatus(ctx, r.SessionID); err != nil || !reflect.DeepEqual(baseline, current) {
			t.Fatal(current, err)
		}
	}
	var stages []provider.CompactionStage
	req.OnCompaction = func(_ context.Context, u provider.CompactionUpdate) error {
		if u.Trigger != provider.CompactionManual {
			return errors.New("wrong trigger")
		}
		stages = append(stages, u.Stage)
		return nil
	}
	out, err := p.(provider.Compactor).Compact(ctx, req)
	if err != nil || out.CompletedAt.IsZero() || !reflect.DeepEqual(stages, []provider.CompactionStage{provider.CompactionStarted, provider.CompactionCompleted}) {
		t.Fatal(out, stages, err)
	}
	p.Close()
	p = open()
	again, err := p.(provider.Compactor).Compact(ctx, req)
	if err != nil || !reflect.DeepEqual(again, out) || len(stages) != 2 {
		t.Fatal("duplicate operation", again, err)
	}
	after, err := p.SessionStatus(ctx, r.SessionID)
	if err != nil || after.State != provider.SessionIdle || !reflect.DeepEqual(after.LastCompaction, &out) || !reflect.DeepEqual(after.LastCommitted, baseline.LastCommitted) {
		t.Fatal(after, err)
	}
	// The prior native position is now a maintenance boundary.
	r.Input = "interrupt next turn"
	_, err = p.Run(ctx, r, provider.Handlers{OnToolCall: Lookup, OnEvent: func(context.Context, provider.Event) error { return refused }})
	if !errors.Is(err, refused) || !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal("interruption", err)
	}
	p.Close()
	p = open()
	if err := p.Rollback(ctx, r.AccountID, r.SessionID); err != nil {
		t.Fatal("rollback past compaction", err)
	}
	if current, err := p.SessionStatus(ctx, r.SessionID); err != nil || !reflect.DeepEqual(after, current) {
		t.Fatal(current, err)
	}
	r.Input = "after switch"
	h := provider.History{Turns: append([]provider.HistoryTurn{first}, History().Turns...)}
	r.Handoff, err = p.PrepareReturn(ctx, r, h, provider.HandoffOptions{})
	if err != nil || r.Handoff.Report().ReusedTurns != 1 {
		t.Fatal("return", err)
	}
	result, err := p.Run(ctx, r, provider.Handlers{OnToolCall: Lookup})
	if err != nil || result.Text != "after" {
		t.Fatal("follow up", result, err)
	}
	if status, err := p.SessionStatus(ctx, r.SessionID); err != nil || status.LastCompaction != nil {
		t.Fatal("stale receipt after run", status, err)
	}
}

// CompactCrash kills a disposable client immediately before or after the
// atomic replacement of the source binding with the compacted candidate.
func CompactCrash(t *testing.T, r provider.Request, url string, open func(home, url string) provider.Provider) {
	ctx := t.Context()
	if stage := os.Getenv("PROVIDER_COMPACT_TEST_STAGE"); stage != "" {
		p := open(os.Getenv("PROVIDER_COMPACT_TEST_HOME"), os.Getenv("PROVIDER_COMPACT_TEST_URL"))
		r.Input, r.RunID = "", ""
		writes := 0
		checkpoint.OnPublicationForTest(func(point string) {
			if point == "before" {
				writes++
			}
			if writes == 2 && point == stage {
				killCrashChild()
			}
		})
		_, err := p.(provider.Compactor).Compact(ctx, provider.CompactRequest{Config: r, OperationID: "maintenance"})
		t.Fatal("missed publication", err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"before", "after"} {
		home := t.TempDir()
		p := open(home, url)
		Record(t, p, r, Lookup)
		before, err := p.SessionStatus(ctx, r.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		p.Close()
		cmd := exec.CommandContext(ctx, exe, "-test.run=^"+t.Name()+"$", "-test.timeout=25s")
		cmd.Env = append(os.Environ(), "PROVIDER_COMPACT_TEST_STAGE="+stage, "PROVIDER_COMPACT_TEST_HOME="+home, "PROVIDER_COMPACT_TEST_URL="+url)
		output, err := cmd.CombinedOutput()
		if err == nil || cmd.ProcessState == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("missing kill at %s: %v %s", stage, err, output)
		}
		for range 2 {
			p = open(home, url)
			status, err := p.SessionStatus(ctx, r.SessionID)
			if err != nil || !reflect.DeepEqual(before.LastCommitted, status.LastCommitted) {
				t.Fatal("lost receipt", stage, status, err)
			}
			if stage == "before" {
				if status.State != provider.SessionRecoveryRequired || status.Compaction == nil || status.LastCompaction != nil {
					t.Fatal(status)
				}
			} else if status.State != provider.SessionIdle || status.Compaction != nil || status.LastCompaction == nil || status.LastCompaction.OperationID != "maintenance" {
				t.Fatal(status)
			}
			p.Close()
		}
		p = open(home, url)
		if stage == "before" {
			if err := p.Rollback(ctx, r.AccountID, r.SessionID); err != nil {
				t.Fatal(err)
			}
		}
		follow := r
		follow.Input = "check-" + stage
		if _, err := p.Run(ctx, follow, provider.Handlers{OnToolCall: Lookup}); err != nil {
			t.Fatal(stage, err)
		}
		p.Close()
	}
}
