package loop

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
)

const (
	saveTime   = 10 * time.Second      // To store something that has already happened.
	steerRetry = 25 * time.Millisecond // While a turn is starting or takes another steer.
)

// save writes what has already happened, also if the turn was cancelled meanwhile.
func (s *Service) save(ctx context.Context, fn func(*store.Tx) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTime)
	defer cancel()
	return s.db.Write(ctx, fn)
}

// drive runs one turn to its end and settles it. It returns nil if the turn was
// committed, or cancelled and rolled back.
func (s *Service) drive(ctx context.Context, a admission, p plan, slot *slot) error {
	stopped, stop := context.WithCancel(ctx) // By Interrupt, or because Core stops.
	defer stop()
	running, cancel := context.WithCancel(stopped) // Also if steering went wrong.
	defer cancel()
	s.occupy(slot, p.turn.run, stop)
	defer s.occupy(slot, "", nil)

	if err := s.db.Write(ctx, func(tx *store.Tx) error { return s.begin(tx, a, p.turn, p.batch) }); err != nil {
		return err
	}
	fault.Point("loop/begin/after-save")
	d := newDriver(s, slot, p.turn, a.choice, p.session)
	s.setPhase(slot, Inference)
	result := make(chan error, 1)
	go func() {
		_, err := p.session.Run(running, provider.RunRequest{RunID: string(p.turn.run), Input: p.batch.text, Images: p.batch.images, Layout: p.batch.layout, Handoff: p.handoff},
			provider.Handlers{OnEvent: d.event, OnToolCall: d.tool, OnCompaction: d.compaction})
		result <- err
	}()
	steerErr := d.steerUntil(running, result, cancel)
	err := errors.Join(<-result, steerErr)
	fault.Point("loop/run/returned")
	s.setPhase(slot, Settling)
	err = s.explain(stopped, a, err)
	return s.settle(ctx, p.turn, a.choice, p.session, err, stopped.Err() != nil, d.returned)
}

// steerUntil steers new inputs into the turn until it ends. The result stays in
// the channel. An error means that the turn cannot continue, and cancels it.
func (d *driver) steerUntil(ctx context.Context, result chan error, cancel context.CancelFunc) error {
	pulse(d.slot.wake) // Something may have arrived while the turn was prepared.
	var retry <-chan time.Time
	for {
		select {
		case err := <-result:
			result <- err
			return nil
		case <-ctx.Done():
			return nil
		case <-d.slot.wake:
		case <-retry:
			retry = nil
		}
		again, err := d.steer(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			cancel()
			return err
		}
		if again && retry == nil {
			retry = time.After(steerRetry)
		}
	}
}

// driver handles the callbacks of one turn. They can overlap. An event can arrive
// before Steer returns, so event never waits for Steer.
type driver struct {
	s       *Service
	slot    *slot
	turn    turn
	saved   accounts.Choice
	session provider.Session
	closed  bool // The provider takes no more input. Only used by steer.

	mu        sync.Mutex
	last      uint64              // The sequence of the last event. An earlier one is a repetition.
	seen      map[string]bool     // The IDs of all calls so far. None can be used again.
	calls     map[string]*call    // Stored and without a stored result.
	returned  map[string]Evidence // Results that the provider has not confirmed yet.
	steered   batch               // On its way until it is recorded or refused.
	releasing bool                // A direct input waits behind the open tools.
}

func newDriver(s *Service, slot *slot, t turn, saved accounts.Choice, session provider.Session) *driver {
	return &driver{s: s, slot: slot, turn: t, saved: saved, session: session, seen: map[string]bool{}, calls: map[string]*call{}, returned: map[string]Evidence{}}
}

type call struct {
	release chan struct{} // Closed to end the wait for the result.
	begun   bool
}

func (d *driver) event(ctx context.Context, e provider.Event) error {
	if e.RunID != string(d.turn.run) {
		return ErrConflict
	}
	asked, isCall := e.Item.(provider.ToolCall)
	d.mu.Lock()
	steered, repeated, reused := d.steered, e.Sequence <= d.last, isCall && d.seen[asked.ID]
	d.mu.Unlock()
	if reused && !repeated {
		return ErrConflict // Before the tool can run a second time.
	}
	fault.Point("loop/event/before-save")
	if err := d.s.save(ctx, func(tx *store.Tx) error { return record(tx, d.turn.Agent, e, steered) }); err != nil {
		return err
	}
	fault.Point("loop/event/after-save")
	if repeated {
		return nil // Its effects have happened.
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.last = e.Sequence
	switch item := e.Item.(type) {
	case provider.ToolCall:
		c := &call{release: make(chan struct{})}
		if d.releasing {
			close(c.release)
		}
		d.calls[item.ID], d.seen[item.ID] = c, true
		d.s.setPhase(d.slot, ToolsRunning)
	case provider.ToolFinished:
		delete(d.calls, item.CallID)
		delete(d.returned, item.CallID)
		if len(d.calls) == 0 {
			d.s.setPhase(d.slot, Inference)
		}
		pulse(d.slot.wake)
	case provider.SteerMessage:
		d.steered, d.releasing = batch{}, false
		pulse(d.slot.wake)
	}
	return nil
}

func (d *driver) compaction(ctx context.Context, u provider.CompactionUpdate) error {
	if u.Stage == provider.CompactionStarted {
		d.s.setPhase(d.slot, Compacting)
		return nil
	}
	d.s.setPhase(d.slot, Inference)
	if u.Stage == provider.CompactionCompleted {
		return d.s.compacted(ctx, d.turn.run)
	}
	return nil
}

func (d *driver) tool(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
	d.mu.Lock()
	open := d.calls[c.ID]
	allowed := open != nil && !open.begun // Stored, and not run before.
	if allowed {
		open.begun = true
	}
	d.mu.Unlock()
	if !allowed {
		return provider.ToolResult{}, provider.ErrProtocol
	}
	fault.Point("loop/tool/before-call")
	result, err := d.s.tools.Call(ctx, Attempt{d.turn.Subject, d.turn.run}, c, open.release)
	fault.Point("loop/tool/after-call")
	if result.Text != "" {
		d.mu.Lock()
		d.returned[c.ID] = Evidence(result.Text)
		d.mu.Unlock()
	}
	return result, err
}

// release ends the waits of all open tools, and of those that start before the
// message is recorded. Call it with mu held.
func (d *driver) release() {
	d.releasing = true
	for _, c := range d.calls {
		select {
		case <-c.release:
		default:
			close(c.release)
		}
	}
}

func (d *driver) refused() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.steered, d.releasing = batch{}, false
}

// steer sends the waiting inputs into the turn, one message at a time. Notices
// wait for open tools, a direct input releases them. It asks to be called again
// while the provider is not ready, and never moves a message to another attempt.
func (d *driver) steer(ctx context.Context) (again bool, err error) {
	if d.closed {
		return false, nil
	}
	// All decisions are about this message. What arrives from now on wakes us again.
	var b batch
	err = d.s.db.Read(ctx, func(tx *store.Tx) (err error) { b, err = load(tx, d.turn.Agent, false); return err })
	if errors.Is(err, errImages) {
		return false, nil // The next turn reports it. This one can go on.
	}
	if err != nil {
		return false, err
	}
	d.mu.Lock()
	underway, busy := !d.steered.empty(), len(d.calls) > 0
	if (underway || b.empty()) && b.direct {
		d.release()
	}
	d.mu.Unlock()
	if b.empty() || underway || busy && !b.direct {
		return false, nil // The recorded message, the result of the tool or a direct input wakes us.
	}
	st, err := d.session.Status(ctx)
	switch {
	case errors.Is(err, provider.ErrSessionNotFound):
		return true, nil
	case err != nil:
		return false, err
	case st.RunRef == nil || st.RunRef.RunID != string(d.turn.run) || st.RunRef.SessionID != d.turn.session:
		return true, nil
	case !b.direct && (st.PendingToolCalls > 0 || st.State == provider.SessionWaitingForTools):
		return true, nil
	}
	ref := *st.RunRef
	err = d.s.db.Write(ctx, func(tx *store.Tx) error { return bindSteer(tx, d.turn, d.saved, ref, b) })
	if errors.Is(err, errChanged) {
		return false, nil // For the next turn.
	}
	if err != nil {
		return false, err
	}
	fault.Point("loop/steer/after-save")
	d.mu.Lock()
	d.steered = b
	d.mu.Unlock()
	receipt, err := d.session.Steer(ctx, provider.SteerRequest{Run: ref, MessageID: b.head(), Text: b.text, Images: b.images, Layout: b.layout})
	fault.Point("loop/steer/after-send")
	if receipt.MessageID != b.head() || receipt.AttemptID != ref.AttemptID {
		return false, errors.Join(provider.ErrSteerUncertain, err)
	}
	switch receipt.State {
	case provider.SteerPending, provider.SteerAccepted, provider.SteerRecorded:
		d.mu.Lock()
		if b.direct && !d.steered.empty() {
			d.release()
		}
		d.mu.Unlock()
		return false, nil
	case provider.SteerUnsent:
		d.refused()
		if e := d.s.save(ctx, func(tx *store.Tx) error { return unsent(tx, d.turn.run, ref.AttemptID, b.head()) }); e != nil {
			return false, e
		}
		if errors.Is(err, provider.ErrSteerBusy) {
			return true, nil
		}
		d.closed = true // Let the turn end before this input starts the next one.
		return false, nil
	case provider.SteerRejected:
		d.refused()
		if e := d.s.save(ctx, func(tx *store.Tx) error { return reject(tx, d.turn.run, receipt) }); e != nil {
			return false, e
		}
		pulse(d.slot.wake)
		return false, nil
	}
	return false, errors.Join(provider.ErrSteerUncertain, err)
}
