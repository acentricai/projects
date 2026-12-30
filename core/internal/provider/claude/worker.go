package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/session"
	"github.com/acentricai/projects/core/internal/provider/internal/steering"
	"github.com/acentricai/projects/core/internal/provider/internal/turn"
	"github.com/acentricai/projects/core/internal/provider/internal/worker"
)

type request struct {
	provider.Request
	Parts              []provider.InputBlock `json:",omitempty"`
	begin              *session.Begin
	Compact, Summary   bool
	notify             provider.CompactionHandler
	NativeID, PromptID string
	Resume, Last       string
	Rollback, Inspect  bool
}

type event struct {
	EffectiveSettings                   *provider.EffectiveSettings
	Compacted                           bool
	Totals                              *provider.Usage
	Type, ID, Name, Text, Session, Last string
	WindowID                            string
	ResetsAt                            int64
	Arguments                           json.RawMessage
	Usage                               *provider.Usage
	Context                             struct{ Used, Window, Threshold json.RawMessage }
	Inspection                          *inspection
	Update                              provider.CompactionUpdate
}

// One worker owns an entire native turn. Killing the process group on abort
// prevents a disconnected MCP handler from becoming a synthetic tool error.
func (p *Provider) run(parent context.Context, r request, bridge *turn.Bridge) (event, error) {
	ctx, fail := context.WithCancelCause(parent)
	defer fail(nil)
	cmd := exec.CommandContext(ctx, p.node, p.host, p.cli)
	cmd.Dir, cmd.Env = p.work(), p.env
	input, output, err := worker.Start(cmd)
	if err != nil {
		return event{}, err
	}
	defer input.Close()
	defer output.Close()
	// Detect worker death even while a handler is waiting for cancellation.
	done := make(chan struct{})
	go func() {
		defer close(done)
		if input.Wait() != nil {
			fail(ErrWorkerLost)
		}
	}()
	enc := json.NewEncoder(input)
	var mu sync.Mutex
	var calls sync.WaitGroup
	if len(r.Layout) > 0 {
		r.Parts, _ = r.Layout.Split(r.Input, r.Images)
		r.Layout, r.Images, r.Input = nil, nil, ""
	}
	if err := enc.Encode(r); err != nil {
		fail(ErrWorkerLost)
	}
	var result event
	var compacting, compacted, authorized bool
	var attempt *steering.Attempt
	var awaiting *time.Timer
	defer func() {
		if awaiting != nil {
			awaiting.Stop()
		}
	}()
	var pendingID, pendingText string
	var pendingImages provider.ImageDigest
	var pendingLayout provider.InputLayout
	sealed := false
	send := func(call context.Context, id, text string, images []provider.Image, layout provider.InputLayout) error {
		mu.Lock()
		defer mu.Unlock()
		if sealed {
			return provider.ErrSteerRejected
		}
		if err := call.Err(); err != nil {
			return err
		}
		if pendingID != "" {
			return ErrIsolation
		}
		pendingID, pendingText, pendingImages = id, text, provider.DigestImages(images)
		pendingLayout = layout
		var parts []provider.InputBlock
		if len(layout) > 0 {
			parts, _ = layout.Split(text, images)
			text, images = "", nil
		}
		if err := enc.Encode(struct {
			Type, ID, Text string
			Images         []provider.Image      `json:",omitempty"`
			Parts          []provider.InputBlock `json:",omitempty"`
		}{"steer", id, text, images, parts}); err != nil {
			fail(ErrWorkerLost)
			return ErrWorkerLost
		}
		return steering.Queued
	}
	scanner := bufio.NewScanner(output)
	scanner.Buffer(nil, 32<<20)
	for scanner.Scan() {
		var e event
		if json.Unmarshal(scanner.Bytes(), &e) != nil || result.Type != "" {
			fail(ErrWorkerLost)
			break
		}
		if ctx.Err() != nil {
			break
		}
		switch e.Type {
		case "authorize":
			if authorized || r.ConfigRevision == 0 || r.begin == nil || bridge == nil {
				fail(ErrIsolation)
				break
			}
			if err := r.begin.Start(r.NativeID, r.PromptID); err != nil {
				fail(err)
				break
			}
			authorized = true
			if enc.Encode(map[string]string{"Type": "authorized"}) != nil {
				fail(ErrWorkerLost)
			}
		case "model_unavailable":
			fail(provider.ErrModel)
		case "unsupported":
			fail(provider.ErrUnsupported)
		case "compaction":
			u := e.Update
			if r.Compact && u.Trigger != provider.CompactionManual || !r.Compact && (bridge == nil || u.Trigger != provider.CompactionAutomatic) {
				fail(ErrIsolation)
				break
			}
			switch u.Stage {
			case provider.CompactionStarted:
				if compacting || r.Compact && compacted {
					fail(ErrIsolation)
					break
				}
				compacting = true
			case provider.CompactionSkipped:
				if r.Compact || !compacting {
					fail(ErrIsolation)
					break
				}
				compacting = false
			case provider.CompactionCompleted:
				if !compacting {
					fail(ErrIsolation)
					break
				}
				compacted = true
				compacting = false
			default:
				fail(ErrIsolation)
			}
			if ctx.Err() != nil {
				break
			}
			notify := r.notify
			if bridge != nil {
				notify = bridge.Compaction
			}
			if notify != nil {
				if err := notify(ctx, u); err != nil {
					fail(err)
				}
			}
		case "ready":
			if bridge == nil || r.begin == nil || attempt != nil {
				fail(ErrIsolation)
				break
			}
			attempt = r.begin.Enable(ctx, send)
		case "steered":
			if awaiting != nil {
				awaiting.Stop()
				awaiting = nil
			}
			mu.Lock()
			id, text, images, layout := pendingID, pendingText, pendingImages, pendingLayout
			pendingID, pendingText, pendingImages = "", "", ""
			mu.Unlock()
			if attempt == nil || id == "" || e.ID != id {
				fail(ErrIsolation)
				break
			}
			m, err := attempt.Record(id, text, images, layout)
			if err != nil {
				fail(err)
				break
			}
			if err := bridge.Steered(ctx, m); err != nil {
				fail(err)
			}
		case "boundary":
			// A sender racing completion either writes first or gets a refusal.
			mu.Lock()
			if attempt == nil || sealed {
				fail(ErrIsolation)
			} else if pendingID != "" {
				// Do not wait forever for a queued command after a terminal result.
				awaiting = time.AfterFunc(10*time.Second, func() { fail(provider.ErrSteerUncertain) })
			} else {
				sealed = true
				if enc.Encode(struct{ Type string }{"finish"}) != nil {
					fail(ErrWorkerLost)
				}
			}
			mu.Unlock()
		case "tool":
			if bridge == nil {
				fail(ErrIsolation)
				break
			}
			execute, err := bridge.Begin(ctx, provider.ToolCall{ID: e.ID, Name: e.Name, Arguments: e.Arguments})
			if err != nil {
				fail(err)
				break
			}
			calls.Go(func() {
				reply, err := execute()
				if err != nil {
					fail(err)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				if ctx.Err() == nil && enc.Encode(struct {
					ID, Text string
					Images   []provider.Image `json:",omitempty"`
					IsError  bool
				}{e.ID, reply.Text, reply.Images, reply.IsError}) != nil {
					fail(ErrWorkerLost)
				}
			})
		case "message":
			if bridge == nil {
				fail(ErrIsolation)
			} else if err := bridge.Message(ctx, e.Text); err != nil {
				fail(err)
			}
		case "inspection":
			if !r.Inspect || e.Inspection == nil || e.Session != r.Resume {
				fail(ErrIsolation)
				break
			}
			result = e
		case "result":
			// A normal resume must keep its ID. A rollback must produce a new one.
			fork := r.Rollback || r.Compact
			if compacting || r.Compact && !compacted || bridge != nil && !sealed || r.Inspect || e.Session == "" || e.Last == "" || (fork && e.Session == r.Resume) || (!fork && e.Session != r.NativeID) {
				fail(ErrIsolation)
				break
			}
			result = e
		case "lost":
			fail(ErrSessionLost)
		case "isolation":
			fail(ErrIsolation)
		case "limit":
			limit := &provider.LimitError{Kind: provider.RateLimit, WindowID: e.WindowID}
			if e.WindowID != "" {
				limit.Kind = provider.UsageLimit
			}
			if e.ResetsAt > 0 && e.ResetsAt <= 253402300799 {
				limit.ResetsAt = time.Unix(e.ResetsAt, 0).UTC()
			}
			fail(errors.Join(ErrTurn, limit))
		case "failure":
			fail(ErrTurn)
		default:
			fail(ErrWorkerLost)
		}
		if ctx.Err() != nil {
			break
		}
	}
	if result.Type == "" || scanner.Err() != nil {
		fail(ErrWorkerLost)
	}
	<-done
	calls.Wait()
	if err := context.Cause(ctx); err != nil {
		return event{}, err
	}
	return result, nil
}
