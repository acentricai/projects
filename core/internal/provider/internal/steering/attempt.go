// Package steering coordinates one active turn's durable input submissions.
package steering

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
	"github.com/acentricai/projects/core/internal/provider/internal/media"
)

// Queued indicates asynchronous submission. Only Record or Reject resolves it.
var Queued = errors.New("steer queued locally")

type Send func(ctx context.Context, clientID, text string, images []provider.Image, layout provider.InputLayout) error
type Save func([]checkpoint.SteerIntent) error

// Attempt serializes journal replacement but holds no locks during native
// calls or application callbacks. Published slices are immutable.
type Attempt struct {
	ctx  context.Context
	ref  provider.RunRef
	send Send
	save Save

	mu     sync.Mutex
	log    []checkpoint.SteerIntent
	flight chan struct{}
	closed bool
	failed error
}

func New(ctx context.Context, ref provider.RunRef, save Save, send Send) *Attempt {
	return &Attempt{ctx: ctx, ref: ref, save: save, send: send}
}

func (a *Attempt) persist(next []checkpoint.SteerIntent) error {
	if err := a.save(next); err != nil {
		a.failed = err
		return err
	}
	a.log = next
	return nil
}

func (a *Attempt) setState(state provider.SteerState) error {
	next := slices.Clone(a.log)
	next[len(next)-1].Receipt.State = state
	return a.persist(next)
}

func (a *Attempt) Steer(ctx context.Context, r provider.SteerRequest) (provider.SteerReceipt, error) {
	out := provider.SteerReceipt{AttemptID: r.Run.AttemptID, MessageID: r.MessageID, State: provider.SteerUnsent}
	if !(provider.SteerMessage{MessageID: r.MessageID, Text: r.Text}).Valid() {
		return out, provider.ErrInvalidRequest
	}
	if _, err := r.Layout.Split(r.Text, r.Images); err != nil {
		return out, err
	}
	if err := media.Validate(r.Images); err != nil {
		return out, err
	}
	images := provider.DigestImages(r.Images)
	digest := checkpoint.TextDigest(r.Text)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.ctx.Err() != nil || r.Run != a.ref {
		return out, provider.ErrStaleRun
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if a.failed != nil {
		return out, a.failed
	}
	for _, s := range a.log {
		if s.Receipt.MessageID == r.MessageID {
			if !slices.Equal(s.Layout, r.Layout) || digest != s.Digest || images != s.ImageDigest {
				return s.Receipt, provider.ErrSteerConflict
			}
			return s.Receipt, stateError(s.Receipt.State)
		}
		if unresolved(s.Receipt.State) {
			return out, provider.ErrSteerBusy
		}
	}
	if a.flight != nil {
		return out, provider.ErrSteerBusy
	}
	intent := checkpoint.SteerIntent{Layout: slices.Clone(r.Layout), Receipt: out, ClientID: checkpoint.UUID(), Digest: digest, ImageDigest: images}
	intent.Receipt.State = provider.SteerPending
	if err := a.persist(append(slices.Clone(a.log), intent)); err != nil {
		return out, err
	}
	a.flight = make(chan struct{})
	a.mu.Unlock()
	dispatch, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(a.ctx, cancel)
	err := a.send(dispatch, intent.ClientID, r.Text, r.Images, intent.Layout)
	stop()
	cancel()
	a.mu.Lock()
	close(a.flight)
	a.flight = nil
	// A completed user item can race the RPC reply.
	current := a.log[len(a.log)-1].Receipt
	if !unresolved(current.State) || err == Queued {
		return current, stateError(current.State)
	}
	state := provider.SteerAccepted
	if errors.Is(err, provider.ErrSteerRejected) {
		state = provider.SteerRejected
	} else if err != nil {
		state = provider.SteerUncertain
	}
	if a.failed != nil {
		err = errors.Join(err, a.failed)
		state = provider.SteerUncertain
	} else if saveErr := a.setState(state); saveErr != nil {
		err = errors.Join(err, saveErr)
		state = provider.SteerUncertain
	}
	out.State = state
	if state == provider.SteerUncertain {
		err = errors.Join(err, provider.ErrSteerUncertain)
	}
	return out, err
}

func stateError(s provider.SteerState) error {
	switch s {
	case provider.SteerRejected:
		return provider.ErrSteerRejected
	case provider.SteerUncertain:
		return provider.ErrSteerUncertain
	}
	return nil
}

func unresolved(s provider.SteerState) bool {
	return s != provider.SteerRejected && s != provider.SteerRecorded
}

// Reject resolves a queued steer that could not be sent before completion.
func (a *Attempt) Reject(id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failed != nil {
		return a.failed
	}
	if len(a.log) == 0 {
		return provider.ErrProtocol
	}
	s := a.log[len(a.log)-1]
	if s.ClientID != id || s.Receipt.State != provider.SteerPending {
		return provider.ErrProtocol
	}
	return a.setState(provider.SteerRejected)
}

// Record durably confirms native evidence before the application event.
func (a *Attempt) Record(clientID, text string, images provider.ImageDigest, layout provider.InputLayout) (provider.SteerMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var zero provider.SteerMessage
	if a.failed != nil {
		return zero, a.failed
	}
	if len(a.log) == 0 {
		return zero, provider.ErrProtocol
	}
	s := a.log[len(a.log)-1]
	if !slices.Equal(layout, s.Layout) || !unresolved(s.Receipt.State) || s.ClientID != clientID || s.Digest != checkpoint.TextDigest(text) || s.ImageDigest != images {
		return zero, provider.ErrProtocol
	}
	if err := a.setState(provider.SteerRecorded); err != nil {
		return zero, err
	}
	return provider.SteerMessage{MessageID: s.Receipt.MessageID, Text: text, ImageDigest: images}, nil
}

// Close precedes checkpoint commit. No late reply may rewrite the binding.
func (a *Attempt) Close() error {
	a.mu.Lock()
	a.closed = true
	flight := a.flight
	a.mu.Unlock()
	if flight != nil {
		<-flight
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failed != nil {
		return a.failed
	}
	if len(a.log) > 0 && unresolved(a.log[len(a.log)-1].Receipt.State) {
		return provider.ErrSteerUncertain
	}
	return nil
}
