package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
	"github.com/acentricai/projects/core/internal/provider/internal/recovery"
	"github.com/acentricai/projects/core/internal/provider/internal/session"
	"github.com/acentricai/projects/core/internal/provider/internal/steering"
)

func TestSteerPermission(t *testing.T) {
	for _, mode := range []string{"steering", "blocks", "steer-direct", "reverse", "late", "cancel-queued", "altered"} {
		t.Run(mode, func(t *testing.T) {
			start := fixture(t)
			p := start()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			req := fixtureRequest(mode)
			if mode == "blocks" {
				req.Input, req.Images, req.Layout = provider.PackInput([]provider.InputBlock{{Text: mode}, {Text: "additional"}})
			}
			var request provider.SteerRequest
			var events []provider.Event
			calls := 0
			res, err := p.Run(ctx, req, provider.Handlers{OnEvent: func(_ context.Context, e provider.Event) error { events = append(events, e); return nil },
				OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
					calls++
					status, err := p.SessionStatus(ctx, req.SessionID)
					if err != nil || status.RunRef == nil {
						return provider.ToolResult{}, errors.New("not ready")
					}
					request = provider.SteerRequest{Run: *status.RunRef, MessageID: "edit", Text: "/compact"}
					if _, err := p.Steer(ctx, request); !errors.Is(err, provider.ErrInvalidRequest) {
						return provider.ToolResult{}, errors.New("accepted command")
					}
					request.Text = "correction"
					if mode == "blocks" {
						request.Text, request.Images, request.Layout = provider.PackInput([]provider.InputBlock{{Text: "correction"}, {Text: "second correction"}})
					}
					receipt, err := p.Steer(ctx, request)
					if err != nil || receipt.State != provider.SteerPending {
						return provider.ToolResult{}, errors.New("missing pending receipt")
					}
					if duplicate, err := p.Steer(ctx, request); err != nil || duplicate != receipt {
						return provider.ToolResult{}, errors.New("duplicate steer")
					}
					if mode == "cancel-queued" {
						cancel()
						return provider.ToolResult{}, ctx.Err()
					}
					return provider.ToolResult{Text: "ok"}, nil
				}})
			if calls != 1 {
				t.Fatal(calls, err)
			}
			p.Close()
			p = start()
			if _, err := p.Steer(t.Context(), request); !errors.Is(err, provider.ErrStaleRun) {
				t.Fatal(err)
			}
			if mode == "cancel-queued" || mode == "altered" || mode == "late" || mode == "reverse" {
				if mode != "cancel-queued" && len(events) != 2 {
					t.Fatal("published unverified continuation", events)
				}
				if !errors.Is(err, provider.ErrSessionLost) || !errors.Is(err, provider.ErrSteerUncertain) {
					t.Fatal(err)
				}
				if mode == "cancel-queued" && !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				report, err := p.InspectRecovery(t.Context(), req.SessionID)
				if err != nil || report.CanAdopt || len(report.Steers) != 1 || report.Steers[0].State != provider.SteerUncertain {
					t.Fatal(report, err)
				}
				if err := p.Rollback(t.Context(), req.SessionID); err != nil {
					t.Fatal(err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			s, err := p.SessionStatus(ctx, req.SessionID)
			if err != nil || s.LastCommitted == nil || len(s.LastCommitted.Steers) != 1 {
				t.Fatal(s, err)
			}
			state := s.LastCommitted.Steers[0].State
			if state != provider.SteerRecorded || res.Text != "second" || res.FinalSequence != 4 || len(events) != 4 || events[1].Kind() != provider.KindToolFinished || events[2].Item != (provider.SteerMessage{MessageID: "edit", Text: request.Text}) || res.Context.UsedTokens != 85 || *res.Usage.InputTokens != 100 || *res.Usage.OutputTokens != 15 {
				t.Fatal(state, res, events)
			}
		})
	}
}

func TestSteerReplay(t *testing.T) {
	var record checkpoint.Record
	record.Begin("run", time.Now(), session.Digest("initial"))
	record.SteerLog = []checkpoint.SteerIntent{{Receipt: provider.SteerReceipt{AttemptID: "attempt", MessageID: "edit", State: provider.SteerPending}, ClientID: "uuid", Digest: session.Digest("new")}}
	for _, input := range []string{"new", "foreign"} {
		report := recovery.New(record)
		items := []provider.Item{provider.UserMessage{Text: "initial"}, provider.AssistantMessage{Text: "first"}, provider.UserMessage{Text: input}, provider.AssistantMessage{Text: "second"}}
		if matchSteers(items, record, &report) {
			recovery.Project(&report, provider.NativeRunUnknown, items, true)
		}
		if report.CanAdopt || !report.ItemsPartial {
			t.Fatal(report)
		}
		if input == "new" {
			if report.Steers[0].State != provider.SteerRecorded || len(report.Items) != 4 || report.Items[2] != (provider.SteerMessage{MessageID: "edit", Text: "new"}) {
				t.Fatal(report)
			}
		} else if len(report.Items) > 0 || report.Steers[0].State != provider.SteerUncertain {
			t.Fatal(report)
		}
	}
}

func TestSteerToolBoundary(t *testing.T) {
	for _, mode := range []string{"ack", "timeout", "cancel", "unsent"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var wire bytes.Buffer
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				g := &promptGroup{c: &client{ctx: ctx, send: json.NewEncoder(&wire)}, session: "s", active: map[int]bool{1: true}, last: 1, tools: map[string]bool{}}
				var saved []checkpoint.SteerIntent
				g.attempt = steering.New(ctx, provider.RunRef{}, func(log []checkpoint.SteerIntent) error { saved = log; return nil }, g.submit)
				for _, id := range []string{"a", "b"} {
					if err := g.tool(update{SessionUpdate: "tool_call", ToolCallID: id}); err != nil {
						t.Fatal(err)
					}
				}
				receipt, err := g.attempt.Steer(ctx, provider.SteerRequest{MessageID: "edit", Text: "correction"})
				if err != nil || receipt.State != provider.SteerPending {
					t.Fatal(receipt, err)
				}
				end := json.RawMessage(`{"stopReason":"end_turn"}`)
				if mode == "unsent" {
					if done, err := g.reply(1, end); err != nil || !done || saved[0].Receipt.State != provider.SteerRejected || wire.Len() != 0 {
						t.Fatal(done, err, saved)
					}
					return
				}
				// Tools can finish in the opposite order to their announcement.
				if err := g.beforeResult(ctx, "b"); err != nil || wire.Len() != 0 {
					t.Fatal("early dispatch", err)
				}
				done := make(chan error, 1)
				go func() { done <- g.beforeResult(ctx, "a") }()
				synctest.Wait()
				if len(done) != 0 || wire.Len() == 0 || len(g.sent) != 1 || g.sent[0].afterTool != "b" {
					t.Fatal("missing handoff", wire.String())
				}
				var want error
				switch mode {
				case "ack":
					if ended, err := g.reply(1, end); err != nil || ended {
						t.Fatal(ended, err)
					}
				case "timeout":
					want = provider.ErrSteerUncertain
				case "cancel":
					cancel()
					want = context.Canceled
				}
				if err := <-done; !errors.Is(err, want) {
					t.Fatalf("got %v, want %v", err, want)
				}
			})
		})
	}
}

func TestSteerInference(t *testing.T) {
	for _, mode := range []string{"early", "partial", "finished", "empty", "misplaced", "crash"} {
		t.Run(mode, func(t *testing.T) {
			p := fixture(t)()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			r := fixtureRequest("inference-" + mode)
			r.Tools = nil
			var events []provider.Event
			var res provider.Result
			var runErr error
			done := make(chan struct{})
			go func() {
				defer close(done)
				res, runErr = p.Run(ctx, r, provider.Handlers{OnEvent: func(_ context.Context, e provider.Event) error { events = append(events, e); return nil }})
			}()
			defer func() { cancel(); <-done }()
			for {
				s, err := p.SessionStatus(ctx, r.SessionID)
				if err == nil && s.RunRef != nil {
					receipt, err := p.Steer(ctx, provider.SteerRequest{Run: *s.RunRef, MessageID: "edit", Text: "correction"})
					if err != nil || receipt.State != provider.SteerPending && receipt.State != provider.SteerRecorded {
						t.Fatal(receipt, err)
					}
					break
				}
				select {
				case <-done:
					t.Fatal("unexpected completion", runErr)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-time.After(time.Millisecond):
				}
			}
			<-done
			if mode == "empty" || mode == "misplaced" || mode == "crash" {
				if !errors.Is(runErr, provider.ErrSteerUncertain) || !errors.Is(runErr, provider.ErrSessionLost) || len(events) != 0 {
					t.Fatal(runErr, events)
				}
				return
			}
			n := len(events)
			if runErr != nil || res.Text != "revised" || n < 2 || events[n-2].Item != (provider.SteerMessage{MessageID: "edit", Text: "correction"}) || events[n-1].Item != (provider.AssistantMessage{Text: "revised"}) {
				t.Fatal(res, runErr, events)
			}
			if mode == "early" {
				if res.Usage != nil || n != 2 {
					t.Fatal(res, events)
				}
			} else if n != 3 || events[0].Item != (provider.AssistantMessage{Text: "partial"}) || res.Usage == nil || *res.Usage.InputTokens != 36 || *res.Usage.OutputTokens != 9 || *res.Usage.CachedInputTokens != 6 {
				t.Fatal(res, events)
			}
			if mode == "finished" && res.Context != nil || mode != "finished" && (res.Context == nil || res.Context.UsedTokens != 80) {
				t.Fatal(res.Context)
			}
		})
	}
}

func TestSteerInterruptGuard(t *testing.T) {
	for _, mode := range []string{"timeout", "cancel-run", "tool-race", "released-tool", "compaction"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, fail := context.WithCancelCause(t.Context())
				defer fail(nil)
				var wire bytes.Buffer
				g := &promptGroup{c: &client{ctx: ctx, fail: fail, send: json.NewEncoder(&wire)}, session: "s", last: 1, active: map[int]bool{1: true}, tools: map[string]bool{}, compacting: map[string]bool{}, restart: func(*counts) int { return 0 }}
				defer g.stop()
				if mode == "compaction" {
					if err := g.compaction(update{CompactionID: "c", Status: "in_progress"}); err != nil {
						t.Fatal(err)
					}
				}
				if mode == "released-tool" {
					g.tools["a"] = false
					g.lastTool = "a"
				}
				if err := g.submit(ctx, "edit", "correction", nil, nil); err != steering.Queued {
					t.Fatal(err)
				}
				if mode == "compaction" {
					if wire.Len() != 0 {
						t.Fatal("interrupted compaction")
					}
					if err := g.compaction(update{CompactionID: "c", Status: "completed"}); err != nil {
						t.Fatal(err)
					}
				}
				if mode == "compaction" || mode == "released-tool" {
					if g.interrupt != nil || len(g.sent) != 1 || !bytes.Contains(wire.Bytes(), []byte("session/prompt")) {
						t.Fatal(wire.String())
					}
					return
				}
				if !bytes.Contains(wire.Bytes(), []byte("session/cancel")) || len(g.sent) != 0 {
					t.Fatal(wire.String())
				}
				switch mode {
				case "timeout":
					<-ctx.Done()
					if !errors.Is(context.Cause(ctx), provider.ErrSteerUncertain) {
						t.Fatal(context.Cause(ctx))
					}
				case "cancel-run":
					fail(context.Canceled)
					if _, err := g.reply(1, json.RawMessage(`{"stopReason":"cancelled"}`)); !errors.Is(err, context.Canceled) {
						t.Fatal(err)
					}
				case "tool-race":
					if err := g.tool(update{SessionUpdate: "tool_call", ToolCallID: "t"}); !errors.Is(err, provider.ErrSteerUncertain) {
						t.Fatal(err)
					}
				}
				if len(g.sent) != 0 || bytes.Contains(wire.Bytes(), []byte("session/prompt")) {
					t.Fatal("unexpected prompt", wire.String())
				}
			})
		})
	}
}

func TestImageSteer(t *testing.T) {
	ctx := t.Context()
	var wire bytes.Buffer
	g := &promptGroup{c: &client{ctx: ctx, send: json.NewEncoder(&wire)}, session: "s", active: map[int]bool{1: true}, last: 1, tools: map[string]bool{"t": true}}
	images := []provider.Image{adaptertest.Swatches(true)}
	if err := g.submit(ctx, "edit", "new", images, nil); !errors.Is(err, provider.ErrUnsupported) || wire.Len() != 0 {
		t.Fatal(err)
	}
	g.c.images = true
	if err := g.submit(ctx, "edit", "new", images, nil); err != steering.Queued || wire.Len() != 0 {
		t.Fatal(err)
	}
	images[0].Data[0] = 0
	g.tools["t"] = false
	if err := g.dispatch(); err != nil {
		t.Fatal(err)
	}
	var msg struct {
		Params struct {
			Prompt []struct {
				Type, Text, MimeType string
				Data                 []byte
			}
		}
	}
	if err := json.Unmarshal(wire.Bytes(), &msg); err != nil {
		t.Fatal(err)
	}
	parts := msg.Params.Prompt
	if len(parts) != 2 || parts[0].Text != "new" || parts[1].Type != "image" || parts[1].MimeType != "image/png" || !bytes.Equal(parts[1].Data, adaptertest.Swatches(true).Data) || g.queuedImages != nil {
		t.Fatal("invalid queued attachment")
	}
	record := checkpoint.Record{PromptID: session.Digest("first"), SteerLog: []checkpoint.SteerIntent{{Digest: session.Digest("new"), ImageDigest: g.sent[0].imageDigest, Receipt: provider.SteerReceipt{State: provider.SteerPending, MessageID: "edit"}}}}
	report := recovery.New(record)
	if matchSteers([]provider.Item{provider.UserMessage{Text: "first"}, provider.UserMessage{Text: "new"}}, record, &report) || report.Steers[0].State != provider.SteerUncertain {
		t.Fatal("text replay confirmed an unverified image")
	}
}

func TestImageCapabilityRequired(t *testing.T) {
	p := fixture(t)()
	r := fixtureRequest("image")
	r.Images = []provider.Image{adaptertest.Swatches(false)}
	_, err := p.Run(t.Context(), r, provider.Handlers{OnToolCall: adaptertest.Lookup})
	if !errors.Is(err, provider.ErrUnsupported) || errors.Is(err, provider.ErrSessionLost) {
		t.Fatal(err)
	}
	if s, err := p.SessionStatus(t.Context(), r.SessionID); err != nil || s.State != provider.SessionIdle || s.LastCommitted != nil {
		t.Fatal(err)
	}
}
