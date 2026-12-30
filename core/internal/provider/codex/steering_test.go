//go:build e2e

package codex

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
)

func TestSteerToolAndRestart(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	var calls atomic.Int32
	const text = "Use the revised label."
	const key = "mailbox-private-key"
	url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
		raw, _ := json.Marshal(in.Input)
		switch calls.Add(1) {
		case 1:
			emit(w, 100, call("one"))
		case 2, 3:
			if strings.Count(string(raw), text) != 1 || strings.Contains(string(raw), key) || !strings.Contains(string(raw), "tool-output") || strings.Index(string(raw), text) < strings.Index(string(raw), "tool-output") {
				t.Errorf("wrong model input: %s", raw)
			}
			emit(w, 120, message("answer"))
		default:
			t.Error("extra request")
			w.WriteHeader(400)
		}
	})
	opts := Options{Profile: provider.Profile{Home: t.TempDir()}}
	p := openFixture(t, opts, url)
	r := request("steering")
	r.RunID = "reusable"
	events := []provider.Event{{RunID: r.RunID, Item: provider.UserMessage{Text: r.Input}}}
	var steer provider.SteerRequest
	h := provider.Handlers{OnEvent: func(_ context.Context, e provider.Event) error {
		events = append(events, e)
		return nil
	}, OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
		var zero provider.ToolResult
		status, err := p.SessionStatus(ctx, r.SessionID)
		if err != nil || status.RunRef == nil {
			return zero, fmt.Errorf("not ready: %v", err)
		}
		steer = provider.SteerRequest{Run: *status.RunRef, MessageID: key, Text: text}
		bad := steer
		bad.Run.AttemptID = "stale"
		if receipt, err := p.Steer(ctx, bad); !errors.Is(err, provider.ErrStaleRun) || receipt.State != provider.SteerUnsent {
			return zero, fmt.Errorf("stale: %+v %v", receipt, err)
		}
		receipt, err := p.Steer(ctx, steer)
		if err != nil || receipt.State != provider.SteerAccepted {
			return zero, fmt.Errorf("receipt: %+v %v", receipt, err)
		}
		if again, err := p.Steer(ctx, steer); err != nil || receipt != again {
			return zero, fmt.Errorf("duplicate: %+v %v", again, err)
		}
		bad = steer
		bad.Text = "changed"
		if _, err := p.Steer(ctx, bad); !errors.Is(err, provider.ErrSteerConflict) {
			return zero, fmt.Errorf("conflict: %v", err)
		}
		bad = steer
		bad.MessageID = "next"
		if _, err := p.Steer(ctx, bad); !errors.Is(err, provider.ErrSteerBusy) {
			return zero, fmt.Errorf("busy: %v", err)
		}
		return provider.ToolResult{Text: "tool-output"}, nil
	}}
	res, err := p.Run(ctx, r, h)
	if err != nil || res.Text != "answer" || res.FinalSequence != 4 || len(events) != 5 || events[2].Kind() != provider.KindToolFinished || events[3].Item != (provider.SteerMessage{MessageID: key, Text: text}) {
		t.Fatalf("run %+v %v events %+v", res, err, events)
	}
	if _, err := p.Steer(ctx, steer); !errors.Is(err, provider.ErrStaleRun) {
		t.Fatal(err)
	}
	data, err := os.ReadFile(p.profile.index)
	if err != nil || strings.Contains(string(data), text) {
		t.Fatal("index retained private input", err)
	}
	p.Close()
	p = openFixture(t, opts, url)
	s, err := p.SessionStatus(ctx, r.SessionID)
	if err != nil || s.RunRef != nil || s.LastCommitted == nil || len(s.LastCommitted.Steers) != 1 || s.LastCommitted.Steers[0].State != provider.SteerRecorded {
		t.Fatal(s, err)
	}
	history := provider.History{Turns: []provider.HistoryTurn{{Events: events, FinalSequence: res.FinalSequence}}}
	optsHistory := provider.HandoffOptions{IncludeTools: true}
	plan, err := p.PrepareHandoff(r, history, optsHistory)
	if err != nil || !strings.Contains(plan.Preview(), text) || strings.Contains(plan.Preview(), key) {
		t.Fatal("handoff", err)
	}
	if _, err := p.PrepareReturn(ctx, r, history, optsHistory); err != nil {
		t.Fatal(err)
	}
	history.Turns[0].Events[3].Item = provider.SteerMessage{MessageID: key, Text: "changed"}
	if _, err := p.PrepareReturn(ctx, r, history, optsHistory); !errors.Is(err, provider.ErrHistoryDiverged) {
		t.Fatal("changed steer", err)
	}
	r.Input = "follow up"
	h.OnEvent = func(ctx context.Context, e provider.Event) error {
		status, err := p.SessionStatus(ctx, r.SessionID)
		if err != nil || status.RunRef == nil || status.RunRef.AttemptID == steer.Run.AttemptID {
			return errors.New("reused run reference")
		}
		if _, err := p.Steer(ctx, steer); !errors.Is(err, provider.ErrStaleRun) {
			return errors.New("accepted old attempt")
		}
		return nil
	}
	if _, err := p.Run(ctx, r, h); err != nil || calls.Load() != 3 {
		t.Fatal(calls.Load(), err)
	}
}

func TestSteerRecovery(t *testing.T) {
	for _, mode := range []string{"cancel", "completed", "images", "blocks"} {
		t.Run(mode, func(t *testing.T) {
			cancelEarly := mode == "cancel"
			var initial, edit []provider.Image
			if mode == "images" || mode == "blocks" {
				initial = []provider.Image{testkit.Swatches(false), testkit.Swatches(true)}
				edit = []provider.Image{testkit.Swatches(true)}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			opts := Options{Profile: provider.Profile{Home: t.TempDir()}}
			var calls atomic.Int32
			url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
				n := calls.Add(1)
				want := initial
				if n > 1 {
					want = append(want, edit...)
				}
				checkImages(t, in, want)
				if mode == "blocks" {
					var types []string
					for _, item := range in.Input {
						if item.Role == "user" {
							for _, part := range item.Content {
								types = append(types, part.Type)
							}
						}
					}
					expected := "input_text input_image input_text input_image"
					if n > 1 {
						expected += " input_text input_image input_text"
					}
					if strings.Join(types, " ") != expected {
						t.Errorf("blocks %v", types)
					}
				}
				if n == 1 {
					emit(w, 100, call("one"))
					return
				}
				emit(w, 120, message("answer"))
			})
			p := openFixture(t, opts, url)
			r := request("recovery")
			r.Images = initial
			r.RunID = "attempt"
			var accepted []byte
			var receipt provider.SteerReceipt
			text := "Record this update"
			var layout provider.InputLayout
			if mode == "blocks" {
				r.Input, r.Images, r.Layout = provider.PackInput([]provider.InputBlock{{Text: "first", Images: initial[:1]}, {Text: "second", Images: initial[1:]}})
				text, edit, layout = provider.PackInput([]provider.InputBlock{{Text: "steer", Images: edit}, {Text: text}})
			}
			res, err := p.Run(ctx, r, provider.Handlers{OnToolCall: func(ctx context.Context, _ provider.ToolCall) (provider.ToolResult, error) {
				status, err := p.SessionStatus(ctx, r.SessionID)
				if err != nil || status.RunRef == nil {
					return provider.ToolResult{}, errors.New("not ready")
				}
				receipt, err = p.Steer(ctx, provider.SteerRequest{Run: *status.RunRef, MessageID: "update", Text: text, Images: edit, Layout: layout})
				if err != nil {
					return provider.ToolResult{}, err
				}
				accepted, err = os.ReadFile(p.profile.index)
				if cancelEarly {
					cancel()
					return provider.ToolResult{}, ctx.Err()
				}
				return provider.ToolResult{Text: "saved"}, err
			}})
			if receipt.State != provider.SteerAccepted || len(accepted) == 0 || strings.Contains(string(accepted), text) {
				t.Fatal(receipt, err)
			}
			if mode == "images" {
				wire := string(accepted)
				if !strings.Contains(wire, string(provider.DigestImages(initial))) || !strings.Contains(wire, string(provider.DigestImages(edit))) || strings.Contains(wire, base64.StdEncoding.EncodeToString(edit[0].Data)) {
					t.Fatal("wrong image journal")
				}
			}
			if cancelEarly {
				if !errors.Is(err, context.Canceled) || !errors.Is(err, provider.ErrSessionLost) || !errors.Is(err, provider.ErrSteerUncertain) {
					t.Fatal(err)
				}
			} else if err != nil || res.FinalSequence != 4 {
				t.Fatal(res, err)
			}
			p.Close()
			if !cancelEarly {
				// Crash window after native completion with only the accepted journal on disk.
				if err := os.WriteFile(p.profile.index, accepted, 0600); err != nil {
					t.Fatal(err)
				}
			}
			p = openFixture(t, opts, url)
			report, err := p.InspectRecovery(t.Context(), r.SessionID)
			if err != nil || len(report.Steers) != 1 || report.Steers[0].MessageID != "update" || report.Steers[0].AttemptID != receipt.AttemptID {
				t.Fatal(report, err)
			}
			if cancelEarly {
				if report.CanAdopt || report.Steers[0].State != provider.SteerUncertain || calls.Load() != 1 {
					t.Fatal(report)
				}
				if err := p.Rollback(t.Context(), r.AccountID, r.SessionID); err != nil {
					t.Fatal(err)
				}
				return
			}
			if !report.CanAdopt || report.Steers[0].State != provider.SteerRecorded || len(report.Items) != 5 || report.Items[0] != r.UserMessage() || report.Items[3] != (provider.SteerMessage{MessageID: "update", Text: text, ImageDigest: provider.DigestImages(edit)}) {
				t.Fatalf("bad evidence %+v", report)
			}
			_, err = p.Adopt(t.Context(), r.AccountID, r.SessionID, provider.Adoption{RunID: r.RunID, EvidenceID: report.EvidenceID, Reconciled: true, FinalSequence: 4})
			if err != nil {
				t.Fatal(err)
			}
			p.Close()
			p = openFixture(t, opts, url)
			s, err := p.SessionStatus(t.Context(), r.SessionID)
			if err != nil || s.LastCommitted == nil || !s.LastCommitted.Adopted || len(s.LastCommitted.Steers) != 1 || s.LastCommitted.Steers[0] != report.Steers[0] || calls.Load() != 2 {
				t.Fatal(s, err)
			}
		})
	}
}

// An application can submit from a separate goroutine while inference is
// active. At the final callback the native turn may already have ended.
func TestSteerInference(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("late-%t", late), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			ready, release := make(chan struct{}), make(chan struct{})
			var edit []provider.Image
			if !late {
				edit = []provider.Image{testkit.Swatches(true)}
			}
			var calls atomic.Int32
			p := fixture(t, func(w http.ResponseWriter, req *http.Request, in inference) {
				switch calls.Add(1) {
				case 1:
					if !late {
						close(ready)
						select {
						case <-release:
						case <-req.Context().Done():
							return
						case <-ctx.Done():
							return
						}
					}
					emit(w, 100, message("original"))
				case 2:
					checkImages(t, in, edit)
					if !strings.Contains(fmt.Sprint(in.Input), "new direction") {
						t.Error("missing steer")
					}
					emit(w, 120, message("revised"))
				default:
					t.Error("extra inference")
					w.WriteHeader(400)
				}
			})
			r := request("inference")
			r.Tools = nil
			var events []provider.Event
			var res provider.Result
			var runErr error
			done := make(chan struct{})
			go func() {
				defer close(done)
				res, runErr = p.Run(ctx, r, provider.Handlers{OnEvent: func(ctx context.Context, e provider.Event) error {
					events = append(events, e)
					if late && len(events) == 1 {
						close(ready)
						select {
						case <-release:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					return nil
				}})
			}()
			select {
			case <-ready:
			case <-done:
				t.Fatal(runErr)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			s, err := p.SessionStatus(ctx, r.SessionID)
			if err != nil || s.RunRef == nil {
				t.Fatal(s, err)
			}
			receipt, err := p.Steer(ctx, provider.SteerRequest{Run: *s.RunRef, MessageID: "edit", Text: "new direction", Images: edit})
			close(release)
			<-done
			t.Logf("state %v err %v, run %v, events %+v", receipt.State, err, runErr, events)
			if receipt.State == provider.SteerRejected && late {
				if !errors.Is(err, provider.ErrSteerRejected) || runErr != nil || res.Text != "original" || calls.Load() != 1 {
					t.Fatal(receipt, err, runErr)
				}
				return
			}
			if err != nil || runErr != nil || res.Text != "revised" || calls.Load() != 2 || len(events) < 2 || len(events) > 3 || events[len(events)-2].Kind() != provider.KindSteerMessage {
				t.Fatal(receipt, err, runErr, res)
			}
			if len(events) == 3 {
				checkUsage(t, res.Usage, 220, 110, 10)
			} else {
				checkUsage(t, res.Usage, 120, 60, 5)
			}
		})
	}
}

func checkImages(t *testing.T, in inference, want []provider.Image) {
	t.Helper()
	n := 0
	for _, item := range in.Input {
		for _, part := range item.Content {
			if part.Type != "input_image" {
				continue
			}
			if n >= len(want) || part.ImageURL != "data:"+want[n].MIMEType+";base64,"+base64.StdEncoding.EncodeToString(want[n].Data) {
				t.Error("unexpected image or attachment order")
				return
			}
			n++
		}
	}
	if n != len(want) {
		t.Errorf("got %d images, want %d", n, len(want))
	}
}
