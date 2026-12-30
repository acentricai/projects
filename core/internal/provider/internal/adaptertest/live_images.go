//go:build live

package adaptertest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
)

// LiveImages checks that both attachments reach a vision model without
// revealing the expected colors in text.
func LiveImages(t *testing.T, p provider.SessionProvider, r adapter.Request, toolName string) {
	for _, mode := range []string{"tool", "inference"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			req := provider.RunRequest{Input: "Write a paragraph describing these two colors.", Images: []provider.Image{Swatches(false)}}
			config := provider.SessionConfig{ID: "images-" + mode, Model: r.Model, Instructions: "Follow the latest user request exactly. Only call tools if asked."}
			edit := provider.SteerRequest{MessageID: "revised", Text: "Change of plan. Give both colors from the first picture and both colors from this new picture, left to right. Reply only with the four English color names, separated by spaces. No more tools.", Images: []provider.Image{Swatches(true)}}
			if mode == "tool" {
				config.Tools = r.Tools
				req.Input = "Remember these colors. Call " + toolName + " once with key 1 and reply with only its returned label."
			}
			s, err := p.CreateSession(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			steer := func(ref provider.RunRef) error {
				req := edit
				req.Run = ref
				_, err := s.Steer(ctx, req)
				return err
			}
			var events []provider.Event
			var res provider.Result
			var runErr error
			done := make(chan struct{})
			go func() {
				defer close(done)
				res, runErr = s.Run(ctx, req, provider.Handlers{
					OnEvent: func(_ context.Context, e provider.Event) error { events = append(events, e); return nil },
					OnToolCall: func(ctx context.Context, call provider.ToolCall) (provider.ToolResult, error) {
						if call.Name != "lookup" || string(call.Arguments) != `{"key":1}` {
							return provider.ToolResult{}, errors.New("unexpected lookup")
						}
						status, err := s.Status(ctx)
						if err != nil || status.RunRef == nil {
							return provider.ToolResult{}, provider.ErrStaleRun
						}
						return provider.ToolResult{Text: "PINE"}, steer(*status.RunRef)
					},
				})
			}()
			defer func() { cancel(); <-done }()
			if mode == "inference" {
				for {
					status, err := s.Status(ctx)
					if err == nil && status.RunRef != nil {
						time.Sleep(300 * time.Millisecond)
						if err := steer(*status.RunRef); err != nil {
							t.Fatal(err)
						}
						break
					}
					select {
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					case <-done:
						t.Fatal("run ended before steer", runErr)
					case <-time.After(10 * time.Millisecond):
					}
				}
			}
			<-done
			if runErr != nil {
				t.Fatal(runErr)
			}
			n := len(events)
			expected := provider.SteerMessage{MessageID: edit.MessageID, Text: edit.Text, ImageDigest: provider.DigestImages(edit.Images)}
			if n < 2 || events[n-2].Item != expected || mode == "tool" && (n < 4 || events[n-3].Kind() != provider.KindToolFinished) || strings.ToLower(strings.TrimSpace(res.Text)) != "blue yellow red green" {
				t.Fatal("incorrect image content or event order", res.Text)
			}
		})
	}
}

// LiveToolImages checks that the next inference sees the tool's images in order.
func LiveToolImages(t *testing.T, p Provider, r adapter.Request, toolName string) {
	t.Helper()
	for _, tc := range []struct{ name, label, prefix, want string }{
		{"mixed", "PINE", "the returned text label followed by ", "pine blue yellow red green"},
		{"images-only", "", "", "blue yellow red green"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := r
			r.SessionID += "-" + tc.name
			r.Instructions = "Follow the latest request exactly. Only use lookup when asked."
			r.Input = "Call " + toolName + " once with key 1. Reply with " + tc.prefix + "the two colors from each of its two images, left to right, in order. Use only English words separated by spaces."
			images := []provider.Image{Swatches(false), Swatches(true)}
			var finished int
			res, err := p.Run(t.Context(), r, provider.Handlers{
				OnToolCall: func(_ context.Context, c provider.ToolCall) (provider.ToolResult, error) {
					if c.Name != "lookup" || string(c.Arguments) != `{"key":1}` {
						return provider.ToolResult{}, errors.New("unexpected tool call")
					}
					return provider.ToolResult{Text: tc.label, Images: images}, nil
				},
				OnEvent: func(_ context.Context, e provider.Event) error {
					if f, ok := e.Item.(provider.ToolFinished); ok {
						if f.ImageDigest != provider.DigestImages(images) || f.Result.Images != nil || f.Result.Text != tc.label {
							return errors.New("incorrect tool result event")
						}
						finished++
					}
					return nil
				},
			})
			if err != nil || finished != 1 || strings.ToLower(strings.TrimSpace(res.Text)) != tc.want {
				t.Fatalf("tool result %q, finished %d, err %v", res.Text, finished, err)
			}
		})
	}
}
