//go:build e2e

package testkit

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
)

type crashPoint struct {
	Stage    string
	Started  time.Time
	RunID    string
	Sequence uint64
	Baseline provider.Result
	Usage    *provider.Usage
	Context  *provider.ContextUsage
}

// Crash runs the actual adapter in a disposable application process. The
// model endpoint stays alive in the parent so a native continuation after
// SIGKILL would be observable. The child never defers Close or Shutdown.
func Crash(t *testing.T, req provider.Request, endpoint func(*testing.T, bool) (string, func() int32), open func(*testing.T, string, string) provider.Provider, extra ...string) {
	t.Helper()
	if stage := os.Getenv("PROVIDER_TEST_KILL_AT"); stage != "" {
		home := os.Getenv("PROVIDER_TEST_HOME")
		p := open(t, home, os.Getenv("PROVIDER_TEST_ENDPOINT"))
		if mode, when, ok := strings.Cut(stage, "/"); ok {
			interruptRecovery(t, p, req, home, mode, when)
			return
		}
		crashChild(t, p, req, home, stage)
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	testName := t.Name()
	kill := func(t *testing.T, ctx context.Context, home, url, stage string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, exe, "-test.run=^"+testName+"$", "-test.timeout=25s")
		cmd.Env = append(os.Environ(), "PROVIDER_TEST_HOME="+home, "PROVIDER_TEST_KILL_AT="+stage, "PROVIDER_TEST_ENDPOINT="+url, "TMPDIR="+home)
		output, err := cmd.CombinedOutput()
		if err == nil || ctx.Err() != nil || cmd.ProcessState == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("child did not die at crash point: %v %s", err, output)
		}
	}
	for _, mode := range append([]string{"rollback"}, extra...) {
		for _, stage := range []string{"publishing", "publishing-return"} {
			if mode == "restore" && stage == "publishing-return" {
				continue
			}
			name := mode
			if stage == "publishing-return" {
				name = "return-" + mode
			}
			t.Run(name, func(t *testing.T) {
				home := t.TempDir()
				url, calls := endpoint(t, false)
				recoveryCrashes(t, req, home, mode, stage, calls, func() provider.Provider { return open(t, home, url) }, func(stage string) { kill(t, t.Context(), home, url, stage) })
			})
		}
	}
	for _, stage := range []string{"first", "handoff", "return", "requested", "effect", "saved", "final", "committed"} {
		t.Run(stage, func(t *testing.T) {
			home := t.TempDir()
			url, calls := endpoint(t, firstAttempt(stage))
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			kill(t, ctx, home, url, stage)
			var point crashPoint
			data, err := os.ReadFile(filepath.Join(home, "point"))
			if err != nil || json.Unmarshal(data, &point) != nil || point.Stage != stage || point.RunID == "" {
				t.Fatalf("missing crash marker: %v", err)
			}
			// Reopen immediately, while the old worker might still be exiting.
			p := open(t, home, url)
			defer p.Close()
			r := req
			s, err := p.SessionStatus(ctx, r.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			if stage == "committed" {
				if s.State != provider.SessionIdle || s.Interrupted != nil || s.LastCommitted == nil || s.LastCommitted.RunID != point.RunID || s.LastCommitted.FinalSequence != point.Sequence || s.LastCommitted.CompletedAt.Before(point.Started) || !reflect.DeepEqual(s.LastCommitted.Usage, point.Usage) || !reflect.DeepEqual(s.LastCommitted.Context, point.Context) {
					t.Fatalf("bad receipt: %+v", s.LastCommitted)
				}
			} else {
				if s.State != provider.SessionRecoveryRequired || s.Interrupted == nil || s.Interrupted.RunID != point.RunID || !s.Interrupted.StartedAt.Equal(point.Started) {
					t.Fatalf("bad interrupted attempt: %+v", s.Interrupted)
				}
				if firstAttempt(stage) {
					if s.LastCommitted != nil {
						t.Fatal("invented baseline")
					}
				} else if c := s.LastCommitted; c == nil || c.RunID != point.Baseline.RunID || c.FinalSequence != point.Baseline.FinalSequence || !reflect.DeepEqual(c.Usage, point.Baseline.Usage) || !reflect.DeepEqual(c.Context, point.Baseline.Context) {
					t.Fatalf("lost prior receipt: %+v", c)
				}
				if _, err := p.Run(ctx, r, noTools()); !errors.Is(err, provider.ErrSessionLost) {
					t.Fatal("unsafe resume", err)
				}
			}
			report, err := p.InspectRecovery(ctx, r.SessionID)
			if stage == "committed" {
				if !errors.Is(err, provider.ErrNoRecoveryRequired) {
					t.Fatal("inspection after commit", err)
				}
			} else {
				_, restore := p.(provider.RestoreProvider)
				if err != nil || report.RunID != point.RunID || report.CanRestore != restore || !report.CanRollback {
					t.Fatalf("unexpected inspection %+v: %v", report, err)
				}
				if len(report.Items) > 0 && report.Items[0] != (provider.UserMessage{Text: "run"}) {
					t.Fatal("included unrelated history", report)
				}
				if stage != "final" && (report.CanAdopt || report.NativeState == provider.NativeRunCompleted) {
					t.Fatal("premature completion", report)
				}
				if !report.CanAdopt {
					ack := provider.Adoption{RunID: point.RunID, EvidenceID: "unverified", FinalSequence: point.Sequence, Reconciled: true}
					if _, err := p.Adopt(ctx, r.AccountID, r.SessionID, ack); !errors.Is(err, provider.ErrCannotAdopt) {
						t.Fatal("unverified adoption", err)
					}
				}
				if report.NativeState == provider.NativeRunAbsent && len(report.Items) != 0 {
					t.Fatal("invented history", report)
				}
				if report.CanAdopt && (report.NativeState != provider.NativeRunCompleted || report.ItemsPartial) {
					t.Fatal("incomplete candidate", report)
				}
			}
			if after, err := p.SessionStatus(ctx, r.SessionID); err != nil || !reflect.DeepEqual(after, s) {
				t.Fatal("inspection changed checkpoint", after, err)
			}
			if calls != nil {
				want := int32(2)
				if firstAttempt(stage) {
					want = 1
				}
				if stage == "final" || stage == "committed" {
					want = 3
				}
				// Give an orphan time to submit a synthetic result before recovery.
				if stage == "effect" || stage == "return" || stage == "saved" {
					time.Sleep(400 * time.Millisecond)
				}
				if got := calls(); got != want {
					t.Fatalf("unexpected model request after application death: got %d want %d", got, want)
				}
			}
			if stage != "committed" {
				var before int32
				if calls != nil {
					before = calls()
				}
				if err := p.Rollback(ctx, r.AccountID, r.SessionID); err != nil {
					t.Fatal(err)
				}
				after, err := p.SessionStatus(ctx, r.SessionID)
				if firstAttempt(stage) {
					if !errors.Is(err, provider.ErrSessionNotFound) {
						t.Fatal(after, err)
					}
				} else if err != nil || after.State != provider.SessionIdle || after.Interrupted != nil || !reflect.DeepEqual(after.LastCommitted, s.LastCommitted) {
					t.Fatal("rollback lost receipt", after, err)
				}
				want := provider.ErrNoRecoveryRequired
				if firstAttempt(stage) {
					want = provider.ErrSessionNotFound
				}
				if err := p.Rollback(ctx, r.AccountID, r.SessionID); !errors.Is(err, want) {
					t.Fatal("repeated rollback", err)
				}
				if calls != nil && calls() != before {
					t.Fatal("rollback sent a prompt")
				}
			}
			r.Input = "resume"
			r.RunID = "followup"
			if _, err := p.Run(ctx, r, noTools()); err != nil {
				t.Fatal("followup", err)
			}
			effect, _ := os.ReadFile(filepath.Join(home, "effect"))
			if (stage == "requested" && len(effect) != 0) || (stage != "requested" && string(effect) != "once") {
				t.Fatal("unexpected external effect", string(effect))
			}
		})
	}
}

func noTools() provider.Handlers {
	return provider.Handlers{OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
		return provider.ToolResult{}, errors.New("unexpected tool replay")
	}}
}

// Signal delivery can lag behind a successful kill syscall on macOS.
// The parent still requires an actual SIGKILL exit status.
func killCrashChild() {
	if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
		panic(err)
	}
	time.Sleep(time.Second)
	panic("SIGKILL was not delivered")
}

func firstAttempt(stage string) bool { return stage == "first" || stage == "handoff" }

func crashChild(t *testing.T, p provider.Provider, r provider.Request, home, stage string) {
	ctx := t.Context()
	point := crashPoint{Stage: stage}
	if !firstAttempt(stage) {
		r.Input = "resume"
		r.RunID = "baseline"
		events := []provider.Event{{RunID: r.RunID, Item: provider.UserMessage{Text: r.Input}}}
		handlers := noTools()
		handlers.OnEvent = func(_ context.Context, e provider.Event) error { events = append(events, e); return nil }
		baseline, err := p.Run(ctx, r, handlers)
		if err != nil || baseline.Usage == nil {
			t.Fatalf("baseline: %v", err)
		}
		point.Baseline = baseline
		if stage == "return" || stage == "publishing-return" {
			r.Input = "run"
			log := provider.History{Turns: append([]provider.HistoryTurn{{Events: events, FinalSequence: baseline.FinalSequence}}, History().Turns...)}
			r.Handoff, err = p.PrepareReturn(ctx, r, log, provider.HandoffOptions{IncludeTools: true})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	r.RunID = "" // exercise generated identity
	if stage == "saved" {
		r.RunID = "app-selected"
	}
	r.Input = "run"
	if stage == "handoff" {
		r.Handoff = Prepare(t, p, r)
	}
	crash := func(at string) {
		if at != stage {
			return
		}
		data, err := json.Marshal(point)
		if err != nil || os.WriteFile(filepath.Join(home, "point"), data, 0600) != nil {
			panic("unable to save test marker")
		}
		killCrashChild()
	}
	if stage == "publishing" || stage == "publishing-return" {
		// The first write arms the pending marker. The second publishes
		// a fully completed turn, after native cleanup and acknowledgments.
		writes := 0
		checkpoint.OnPublicationForTest(func(when string) {
			if when == "before" {
				writes++
				if writes == 2 {
					crash(stage)
				}
			}
		})
	}
	res, err := p.Run(ctx, r, provider.Handlers{
		OnEvent: func(ctx context.Context, e provider.Event) error {
			s, err := p.SessionStatus(ctx, r.SessionID)
			if err != nil || s.RunID != e.RunID || s.Interrupted != nil || s.StartedAt.IsZero() || (r.RunID != "" && r.RunID != e.RunID) {
				return errors.New("inconsistent active identity")
			}
			if !firstAttempt(stage) && (s.LastCommitted == nil || s.LastCommitted.RunID != "baseline") {
				return errors.New("missing active baseline")
			}
			point.Started = s.StartedAt
			point.RunID = e.RunID
			point.Sequence = e.Sequence
			switch v := e.Item.(type) {
			case provider.ToolCall:
				crash("requested")
			case provider.ToolFinished:
				crash("saved")
			case provider.AssistantMessage:
				if v.Text == "answer" {
					crash("final")
				}
			}
			return nil
		},
		OnToolCall: func(_ context.Context, c provider.ToolCall) (provider.ToolResult, error) {
			if c.ID != "t2" {
				file, err := os.OpenFile(filepath.Join(home, "effect"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
				if err != nil {
					return provider.ToolResult{}, err
				}
				_, err = file.WriteString("once")
				if err = errors.Join(err, file.Close()); err != nil {
					return provider.ToolResult{}, err
				}
				crash("first")
				crash("handoff")
				crash("return")
				crash("effect")
			}
			return provider.ToolResult{Text: c.ID, IsError: c.ID == "t2"}, nil
		},
	})
	if err != nil || res.RunID != point.RunID || res.FinalSequence != point.Sequence || res.Usage == nil {
		t.Fatal("run stopped early", res, err)
	}
	point.Usage = res.Usage
	point.Context = res.Context
	crash("committed")
	t.Fatal("missed crash point")
}
