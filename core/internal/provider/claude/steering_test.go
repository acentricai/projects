package claude

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
	"github.com/acentricai/projects/core/internal/provider/internal/session"
)

// The result of the tool that a steer arrives with can reach the model first. The
// model then answers once without the steer, and again with it. Both are correct,
// as long as the steer arrives exactly once and before the final answer.
func TestSteer(t *testing.T) {
	const early = "early"
	for _, mode := range []string{"tool", "multiple", "late", "images", "blocks"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			const text = "new-instruction"
			home := t.TempDir()
			var initial, edit []provider.Image
			if mode == "images" || mode == "blocks" {
				initial = []provider.Image{adaptertest.Swatches(false), adaptertest.Swatches(true)}
				edit = []provider.Image{adaptertest.Swatches(false)}
			}
			url, count := fixtureEndpoint(t, func(i int, w wire) string {
				if i == 2 && mode != "late" && !strings.Contains(string(w.Messages), text) {
					return early
				}
				if mode == "images" {
					data := string(w.Messages)
					want := initial
					if i > 1 {
						want = append(want, edit...)
					}
					if strings.Count(data, `"type":"image"`) != len(want) {
						t.Error("unexpected image count")
					}
					for _, im := range want {
						_, tail, ok := strings.Cut(data, base64.StdEncoding.EncodeToString(im.Data))
						if !ok {
							t.Error("missing attachment")
							break
						}
						data = tail
					}
				}
				if mode == "blocks" {
					data := string(w.Messages)
					a, b, c := strings.Index(data, "first-block"), strings.Index(data, base64.StdEncoding.EncodeToString(initial[0].Data)), strings.Index(data, "second-block")
					if a < 0 || b < a || c < b {
						t.Fatal("lost initial block order")
					}
					if i > 1 && !strings.Contains(data, "steer-block") {
						t.Error("missing first steer block")
					}
				}
				if i == 1 && mode == "multiple" {
					return lookup + "|" + lookup
				}
				if i == 1 && (mode == "tool" || mode == "images" || mode == "blocks") {
					return lookup
				}
				if i == 1 {
					return "interim"
				}
				if strings.Count(string(w.Messages), text) != 1 {
					t.Error("missing or duplicated steer")
				}
				if mode != "late" {
					want := 1
					if mode == "multiple" {
						want = 2
					}
					before, _, _ := strings.Cut(string(w.Messages), text)
					if strings.Count(before, "tool-output") != want {
						t.Error("missing tool output before steer", string(w.Messages))
					}
				}
				return "final"
			})
			open := func() *testProvider {
				return openFixture(t, Options{Profile: provider.Profile{Home: home, AccountID: "demo"}}, url)
			}
			p := open()
			r := example("demo", "initial")
			r.Images = initial
			editText := text
			var layout provider.InputLayout
			if mode == "blocks" {
				r.Input, r.Images, r.Layout = provider.PackInput([]provider.InputBlock{{Text: "first-block", Images: initial[:1]}, {Text: "second-block", Images: initial[1:]}})
				editText, edit, layout = provider.PackInput([]provider.InputBlock{{Text: "steer-block", Images: edit}, {Text: text}})
			}
			var pending []byte
			path := filepath.Join(filepath.Dir(p.work()), session.Digest(r.SessionID)+".json")
			send := func() error {
				s, err := p.SessionStatus(ctx, r.SessionID)
				if err != nil || s.RunRef == nil {
					return errors.New("missing run reference")
				}
				req := provider.SteerRequest{Run: *s.RunRef, MessageID: "key", Text: editText, Images: edit, Layout: layout}
				receipt, err := p.Steer(ctx, req)
				if err != nil {
					return err
				}
				if receipt.State != provider.SteerPending && receipt.State != provider.SteerRecorded {
					return errors.New("bad state")
				}
				if _, err := p.Steer(ctx, req); err != nil {
					return err
				}
				return nil
			}
			var events []provider.Event
			res, err := p.Run(ctx, r, provider.Handlers{OnEvent: func(_ context.Context, e provider.Event) error {
				events = append(events, e)
				if v, ok := e.Item.(provider.AssistantMessage); ok {
					if v.Text == "interim" {
						return send()
					}
					var err error
					pending, err = os.ReadFile(path)
					return err
				}
				return nil
			}, OnToolCall: func(_ context.Context, c provider.ToolCall) (provider.ToolResult, error) {
				if c.ID != "toolu_1" {
					return provider.ToolResult{Text: "tool-output"}, nil
				}
				return provider.ToolResult{Text: "tool-output"}, send()
			}})
			requests, steers := 2, 0
			for _, e := range events {
				switch v := e.Item.(type) {
				case provider.AssistantMessage:
					if v.Text == early {
						requests = 3
					}
				case provider.SteerMessage:
					steers++
				}
			}
			if err != nil || res.Text != "final" || steers != 1 || len(events) < 2 || events[len(events)-2].Item != (provider.SteerMessage{MessageID: "key", Text: editText, ImageDigest: provider.DigestImages(edit)}) || int(count.Load()) != requests {
				t.Fatalf("result %+v, %v events %+v count %d", res, err, events, count.Load())
			}
			n := int64(requests)
			if *res.Usage.InputTokens != 45*n || *res.Usage.OutputTokens != 15*n || *res.Usage.CachedInputTokens != 6*n || res.Usage.CacheWriteTokens == nil || *res.Usage.CacheWriteTokens != 5*n {
				t.Fatal("usage", *res.Usage.InputTokens, *res.Usage.OutputTokens)
			}
			p.Close()
			if err := os.WriteFile(path, pending, 0600); err != nil {
				t.Fatal(err)
			}
			p = open()
			report, err := p.InspectRecovery(ctx, r.SessionID)
			if err != nil || !report.CanAdopt || len(report.Steers) != 1 || report.Steers[0].State != provider.SteerRecorded {
				t.Fatal(report, err)
			}
			if (mode == "images" || mode == "blocks") && (len(report.Items) != requests+3 || report.Items[0] != r.UserMessage() || report.Items[requests+1] != events[requests].Item) {
				t.Fatal("lost image digests", report)
			}
			if _, err := p.Adopt(ctx, r.SessionID, provider.Adoption{RunID: report.RunID, FinalSequence: res.FinalSequence, Reconciled: true, EvidenceID: report.EvidenceID}); err != nil {
				t.Fatal(err)
			}
			p.Close()
			p = open()
			r.Layout = nil
			r.Input = "again"
			r.Images = nil
			if _, err := p.Run(ctx, r, provider.Handlers{OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
				return provider.ToolResult{}, errors.New("replayed tool")
			}}); err != nil {
				t.Fatal(err)
			}
			if len(pending) == 0 {
				t.Fatal("missing pending journal")
			}
		})
	}
}

func TestSteerInterrupted(t *testing.T) {
	start, count := fixture(t, func(i int, _ wire) string { return lookup })
	p := start()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := example("cancel", "original")
	_, err := p.Run(ctx, r, provider.Handlers{OnToolCall: func(ctx context.Context, _ provider.ToolCall) (provider.ToolResult, error) {
		s, err := p.SessionStatus(ctx, r.SessionID)
		if err != nil || s.RunRef == nil {
			return provider.ToolResult{}, errors.New("missing run")
		}
		if _, err = p.Steer(ctx, provider.SteerRequest{Run: *s.RunRef, MessageID: "edit", Text: "unconfirmed"}); err != nil {
			return provider.ToolResult{}, err
		}
		cancel()
		return provider.ToolResult{}, ctx.Err()
	}})
	if !errors.Is(err, provider.ErrSteerUncertain) || !errors.Is(err, provider.ErrSessionLost) || !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	p.Close()
	p = start()
	report, err := p.InspectRecovery(t.Context(), r.SessionID)
	if err != nil || report.CanAdopt || len(report.Steers) != 1 || report.Steers[0].State != provider.SteerUncertain || count.Load() != 1 {
		t.Fatal(report, err)
	}
	if err := p.Rollback(t.Context(), r.SessionID); err != nil {
		t.Fatal(err)
	}
}

// Leave the inference open indefinitely. Only an actual interruption can
// reach the revised request, so a queued follow-up cannot pass this test.
func TestSteerInference(t *testing.T) {
	for _, mode := range []string{"before-text", "partial", "after-tool"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			const correction = "use-revised-label"
			r := example("inference", "original-label")
			at := 1
			if mode == "after-tool" {
				at = 2
			} else {
				r.Tools = nil
			}
			var p *testProvider
			interrupted := make(chan struct{})
			url, count := streamEndpoint(t, func(i int, req wire, w http.ResponseWriter, httpReq *http.Request) string {
				if i < at {
					return lookup
				}
				if i > at {
					messages := string(req.Messages)
					if strings.Count(messages, correction) != 1 || !strings.Contains(messages, "original-label") || at == 2 && strings.Count(messages, "tool-output") != 1 {
						t.Error("missing or duplicated history", messages)
					}
					return "revised"
				}
				if mode == "partial" {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, `event: message_start
data: {"type":"message_start","message":{"id":"msg_0","type":"message","role":"assistant","model":%q,"content":[],"stop_reason":null,"usage":{"input_tokens":32,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial"}}

`, model)
					w.(http.Flusher).Flush()
				}
				s, err := p.SessionStatus(ctx, r.SessionID)
				if err != nil || s.RunRef == nil {
					t.Error("missing run", err)
					return "unexpected"
				}
				receipt, err := p.Steer(ctx, provider.SteerRequest{Run: *s.RunRef, MessageID: "edit", Text: correction})
				if err != nil || receipt.State != provider.SteerPending && receipt.State != provider.SteerRecorded {
					t.Error(receipt, err)
					return "unexpected"
				}
				select {
				case <-httpReq.Context().Done():
					close(interrupted)
				case <-ctx.Done():
					t.Error("inference was not interrupted")
				}
				return ""
			}, 0, 34, model, nil)
			opts := Options{Profile: provider.Profile{Home: t.TempDir(), AccountID: "demo"}}
			p = openFixture(t, opts, url)
			var events []provider.Event
			calls := 0
			res, err := p.Run(ctx, r, provider.Handlers{
				OnEvent: func(_ context.Context, e provider.Event) error { events = append(events, e); return nil },
				OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
					calls++
					return provider.ToolResult{Text: "tool-output"}, nil
				},
			})
			if err != nil {
				t.Fatal(err, events)
			}
			select {
			case <-interrupted:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			n := len(events)
			if calls != at-1 || count.Load() != int32(at+1) || res.Text != "revised" || n < 2 || events[n-2].Item != (provider.SteerMessage{MessageID: "edit", Text: correction}) || events[n-1].Item != (provider.AssistantMessage{Text: "revised"}) {
				t.Fatal(calls, count.Load(), res, events)
			}
			if res.Usage == nil || *res.Usage.InputTokens != int64(45*at) || *res.Usage.OutputTokens != int64(15*at) {
				t.Fatal("incorrect usage", res.Usage)
			}
			p.Close()
			resumed := openFixture(t, opts, url)
			r.Input = "follow-up"
			if _, err := resumed.Run(ctx, r, provider.Handlers{OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
				return provider.ToolResult{}, errors.New("replayed tool")
			}}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A message that was steered into a finished turn belongs to the conversation. A
// later interrupted turn is rolled back around it, and the model still sees it.
func TestRollbackKeepsSteer(t *testing.T) {
	const correction = "use-revised-label"
	ctx := t.Context()
	r := example("kept", "original")
	var p *testProvider
	var steered bool
	start, _ := fixture(t, func(_ int, req wire) string {
		// The steer arrives with the tool result or just after the next answer.
		messages := string(req.Messages)
		switch {
		case strings.Contains(messages, "interrupted-input"):
			return lookup
		case strings.Contains(messages, "follow-input"):
			if strings.Count(messages, correction) != 1 || !strings.Contains(messages, "revised") {
				t.Error("the rollback changed the conversation", messages)
			}
			return "done"
		case !strings.Contains(messages, "tool_result"):
			return lookup
		case strings.Contains(messages, correction):
			return "revised"
		}
		return "early"
	})
	p = start()
	h := provider.Handlers{OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
		if !steered {
			steered = true
			s, err := p.SessionStatus(ctx, r.SessionID)
			if err != nil || s.RunRef == nil {
				return provider.ToolResult{}, errors.New("missing run")
			}
			if _, err := p.Steer(ctx, provider.SteerRequest{Run: *s.RunRef, MessageID: "edit", Text: correction}); err != nil {
				return provider.ToolResult{}, err
			}
		}
		return adaptertest.Lookup(ctx, c)
	}}
	if res, err := p.Run(ctx, r, h); err != nil || res.Text != "revised" {
		t.Fatal(res, err)
	}
	r.Input = "interrupted-input"
	stop := errors.New("interrupted")
	if _, err := p.Run(ctx, r, provider.Handlers{OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
		return provider.ToolResult{}, stop
	}}); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	p.Close()
	p = start()
	if report, err := p.InspectRecovery(ctx, r.SessionID); err != nil || !report.CanRollback {
		t.Fatal(report, err)
	}
	if err := p.Rollback(ctx, r.SessionID); err != nil {
		t.Fatal(err)
	}
	r.Input = "follow-input"
	if res, err := p.Run(ctx, r, h); err != nil || res.Text != "done" {
		t.Fatal(res, err)
	}
}
