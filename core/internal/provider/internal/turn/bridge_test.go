package turn_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
	"github.com/acentricai/projects/core/internal/provider/internal/turn"
)

var tools = []provider.Tool{{Name: "lookup", InputSchema: json.RawMessage(`{"type":"object"}`)}}

var request = adapter.Request{AccountID: "account", SessionID: "session", Model: "model", Input: "test", Tools: tools}

func lookup(id string) provider.ToolCall {
	return provider.ToolCall{ID: id, Name: "lookup", Arguments: json.RawMessage(`{"order":42}`)}
}

// A scripted native caller asks once, receives the real result and continues.
func ExampleBridge() {
	ctx := context.Background()
	b, err := turn.New(request, provider.Handlers{
		OnEvent: func(_ context.Context, e provider.Event) error {
			switch item := e.Item.(type) {
			case provider.AssistantMessage:
				fmt.Println("assistant", item.Text)
			case provider.ToolCall:
				fmt.Println("saved request", item.ID)
			case provider.ToolFinished:
				fmt.Println("saved outcome", item.CallID, item.Result.Text)
			}
			return nil
		},
		OnToolCall: func(_ context.Context, c provider.ToolCall) (provider.ToolResult, error) {
			fmt.Println("executed", c.Name)
			return provider.ToolResult{Text: "shipped"}, nil
		},
	})
	if err != nil {
		panic(err)
	}
	if err := b.Message(ctx, "Checking."); err != nil {
		panic(err)
	}
	res, err := b.Call(ctx, lookup("call-1"))
	if err != nil {
		panic(err)
	}
	if err := b.Message(ctx, "Order 42 has "+res.Text+"."); err != nil {
		panic(err)
	}
	// Output:
	// assistant Checking.
	// saved request call-1
	// executed lookup
	// saved outcome call-1 shipped
	// assistant Order 42 has shipped.
}

func TestFailureStopsDelivery(t *testing.T) {
	for _, stage := range []string{"request", "execute", "outcome"} {
		t.Run(stage, func(t *testing.T) {
			want := errors.New("local failure")
			var trace []string
			record := func(step string) error {
				trace = append(trace, step)
				if step == stage {
					return want
				}
				return nil
			}
			b, err := turn.New(request, provider.Handlers{
				OnEvent: func(_ context.Context, e provider.Event) error {
					if _, ok := e.Item.(provider.ToolCall); ok {
						return record("request")
					}
					return record("outcome")
				},
				OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
					return provider.ToolResult{Text: "shipped"}, record("execute")
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"first", "later"} {
				got, err := b.Call(t.Context(), lookup(id))
				if !errors.Is(err, want) || got.Text != "" || got.IsError || got.Images != nil {
					t.Fatalf("unexpected delivery %v, %v", got, err)
				}
			}
			steps := []string{"request", "execute", "outcome"}
			if !slices.Equal(trace, steps[:slices.Index(steps, stage)+1]) {
				t.Fatal(trace)
			}
		})
	}
}

func TestRefusedToolCanContinue(t *testing.T) {
	count := 0
	b, err := turn.New(request, provider.Handlers{
		OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
			count++
			return provider.ToolResult{Text: "Access denied", IsError: true}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := b.Call(t.Context(), lookup("1"))
	if err != nil || !res.IsError {
		t.Fatal(res, err)
	}
	if err := b.Message(t.Context(), "I cannot access the order."); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Call(t.Context(), lookup("1")); err == nil || count != 1 {
		t.Fatal("duplicate call accepted")
	}
}

func TestRejectBeforeExecution(t *testing.T) {
	if _, err := turn.New(request, provider.Handlers{}); err == nil {
		t.Fatal("missing handler accepted")
	}
	for _, c := range []provider.ToolCall{
		lookup(""), {Name: "undeclared", ID: "a", Arguments: json.RawMessage("{}")},
		{Name: "lookup", ID: "b", Arguments: json.RawMessage("[1]")},
	} {
		b, err := turn.New(request, provider.Handlers{
			OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
				t.Fatal("unexpected execution")
				return provider.ToolResult{}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Call(t.Context(), c); err == nil {
			t.Fatal("invalid call accepted")
		}
	}
}

func TestCancelDuringAcknowledgment(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b, err := turn.New(request, provider.Handlers{
		OnEvent: func(context.Context, provider.Event) error { cancel(); return nil },
		OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
			t.Fatal("executed canceled call")
			return provider.ToolResult{}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Call(ctx, lookup("c")); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestIndependentToolsOverlap(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	var events []provider.Event // OnEvent must be serialized even under -race.
	b, err := turn.New(request, provider.Handlers{
		OnEvent: func(_ context.Context, e provider.Event) error { events = append(events, e); return nil },
		OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
			started <- struct{}{}
			select {
			case <-release:
				return provider.ToolResult{Text: c.ID}, nil
			case <-ctx.Done():
				return provider.ToolResult{}, ctx.Err()
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	for _, id := range []string{"1", "2"} {
		go func() { _, err := b.Call(ctx, lookup(id)); done <- err }()
	}
	for range 2 {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("tools blocked each other")
		}
	}
	if n := b.PendingToolCalls(); n != 2 {
		t.Fatal(n)
	}
	close(release)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if n := b.PendingToolCalls(); n != 0 {
		t.Fatal(n)
	}
	if len(events) != 4 {
		t.Fatal(events)
	}
}

func TestFinalSequenceAndOwnership(t *testing.T) {
	ctx := t.Context()
	req := request
	req.RunID = "attempt"
	var saved []provider.Event
	b, err := turn.New(req, provider.Handlers{
		OnEvent: func(_ context.Context, e provider.Event) error {
			saved = append(saved, e)
			if c, ok := e.Item.(provider.ToolCall); ok {
				c.Arguments[0] = '!'
			}
			return nil
		},
		OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
			if !json.Valid(c.Arguments) {
				t.Fatal("event mutation reached executor")
			}
			return provider.ToolResult{Text: "ok"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Message(ctx, "same"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Call(ctx, lookup("id")); err != nil {
		t.Fatal(err)
	}
	if err := b.Message(ctx, "same"); err != nil {
		t.Fatal(err)
	}
	result, err := b.Finish(ctx, provider.Result{Text: "same"})
	if err != nil || result.RunID != req.RunID || result.FinalSequence != 4 || len(saved) != 4 {
		t.Fatal(result, err)
	}
	for i, e := range saved {
		if e.RunID != result.RunID || e.Sequence != uint64(i+1) {
			t.Fatal(e)
		}
	}
}

func TestFinishRequiresAcknowledgedAnswer(t *testing.T) {
	ctx := t.Context()
	req := request
	req.Tools = nil
	var last string
	for range 2 {
		b, err := turn.New(req, provider.Handlers{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Finish(ctx, provider.Result{}); !errors.Is(err, provider.ErrProtocol) {
			t.Fatal(err)
		}
		if err := b.Message(ctx, "final"); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Finish(ctx, provider.Result{Text: "different"}); !errors.Is(err, provider.ErrProtocol) {
			t.Fatal(err)
		}
		res, err := b.Finish(ctx, provider.Result{Text: "final"})
		if err != nil || res.FinalSequence != 1 || res.RunID == last || res.RunID == "" {
			t.Fatal(res, err)
		}
		last = res.RunID
	}
}

func TestFailedCallbackStopsQueuedTools(t *testing.T) {
	ctx := t.Context()
	denied := errors.New("stop")
	calls := 0
	b, err := turn.New(request, provider.Handlers{OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
		calls++
		return provider.ToolResult{}, denied
	}})
	if err != nil {
		t.Fatal(err)
	}
	a, err := b.Begin(ctx, lookup("1"))
	if err != nil {
		t.Fatal(err)
	}
	later, err := b.Begin(ctx, lookup("2"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a(); !errors.Is(err, denied) {
		t.Fatal(err)
	}
	if _, err := later(); !errors.Is(err, denied) || calls != 1 {
		t.Fatal(err, calls)
	}
	if _, err := b.Finish(ctx, provider.Result{Text: "done"}); !errors.Is(err, denied) {
		t.Fatal(err)
	}
}

func TestToolImages(t *testing.T) {
	images := []provider.Image{adaptertest.Swatches(false), adaptertest.Swatches(true)}
	digest := provider.DigestImages(images)
	var finished int
	b, err := turn.New(request, provider.Handlers{
		OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
			return provider.ToolResult{Images: images}, nil
		},
		OnEvent: func(_ context.Context, e provider.Event) error {
			if f, ok := e.Item.(provider.ToolFinished); ok {
				finished++
				if f.ImageDigest != digest || f.Result.Images != nil || f.Result.Text != "" {
					t.Error("incorrect result projection")
				}
				images[0].Data[0]++
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := b.Call(t.Context(), lookup("first"))
	if err != nil || provider.DigestImages(out.Images) != digest || finished != 1 {
		t.Fatal("result changed during acknowledgement", err)
	}
	// A second call sees the corrupted attachment and must stop before delivery.
	out, err = b.Call(t.Context(), lookup("second"))
	if !errors.Is(err, provider.ErrInvalidRequest) || errors.Is(err, provider.ErrInvalidInput) || out.Images != nil || finished != 1 {
		t.Fatal("delivered corrupt tool image", err)
	}
}

func TestInvalidInputIsSpecific(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input bool
		set   func(*adapter.Request)
	}{
		{"text", true, func(r *adapter.Request) { r.Input = " " }},
		{"blocks", true, func(r *adapter.Request) { r.Layout = provider.InputLayout{{TextBytes: 3}} }},
		{"image", true, func(r *adapter.Request) { r.Images = []provider.Image{{MIMEType: "image/png", Data: []byte("broken")}} }},
		{"model", false, func(r *adapter.Request) { r.Model = "" }},
		{"tools", false, func(r *adapter.Request) { r.Tools = []provider.Tool{{Name: "test"}} }},
	} {
		r := request
		tc.set(&r)
		_, err := turn.New(r, provider.Handlers{OnToolCall: adaptertest.Lookup})
		if !errors.Is(err, provider.ErrInvalidRequest) || errors.Is(err, provider.ErrInvalidInput) != tc.input {
			t.Error(tc.name, err)
		}
	}
}
