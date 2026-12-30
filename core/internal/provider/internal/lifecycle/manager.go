// Package lifecycle coordinates admission, status and shutdown for one profile.
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
	"github.com/acentricai/projects/core/internal/provider/internal/turn"
)

type Manager struct {
	reads     map[string]*read
	sessions  *Sessions
	mu        sync.Mutex
	limit     int
	active    map[string]*operation
	completed uint64
	closing   bool
	wg        sync.WaitGroup
	cleanup   func() error
	done      chan struct{}
	closeErr  error // read only after done closes
}

type operation struct {
	revision    uint64
	compaction  *provider.CompactionAttempt
	lastCompact *provider.CompactResult
	ctx         context.Context
	cancel      context.CancelFunc
	started     time.Time
	previous    *provider.RunCheckpoint
	model       string
	ref         provider.RunRef
	steering    provider.Steering
	bridge      *turn.Bridge // nil for recovery operations
}

func Validate(o provider.RuntimeOptions) error {
	if o.MaxConcurrentRuns < 0 {
		return fmt.Errorf("%w: MaxConcurrentRuns cannot be negative", provider.ErrInvalidRequest)
	}
	return nil
}

func New(o provider.RuntimeOptions, cleanup func() error) *Manager {
	return &Manager{limit: o.MaxConcurrentRuns, active: make(map[string]*operation), cleanup: cleanup, done: make(chan struct{})}
}

// Begin reserves the session and its capacity in one critical section.
// Defer the returned function until native work and checkpointing are complete.
func (m *Manager) Begin(ctx context.Context, r provider.Request, b *turn.Bridge) (context.Context, func(), error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := r.SessionID
	switch {
	case ctx.Err() != nil:
		return nil, nil, ctx.Err()
	case !validID(id):
		return nil, nil, provider.ErrInvalidRequest
	case m.closing:
		return nil, nil, provider.ErrClosed
	case m.active[id] != nil:
		return nil, nil, provider.ErrSessionBusy
	case m.limit > 0 && len(m.active) >= m.limit:
		return nil, nil, provider.ErrCapacityExceeded
	}
	if m.sessions != nil {
		if err := m.sessions.admit(r); err != nil {
			return nil, nil, err
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	m.active[id] = &operation{revision: r.ConfigRevision, ctx: ctx, cancel: cancel, started: time.Now(), model: r.Model, bridge: b}
	m.wg.Add(1)
	return ctx, func() {
		m.mu.Lock()
		delete(m.active, id)
		m.completed++
		m.mu.Unlock()
		cancel()
		m.wg.Done()
	}, nil
}

// Previous publishes the loaded receipt before native work starts. Handlers
// can read status without touching the filesystem or the delivery lock.
func (m *Manager) Previous(id string, c *provider.RunCheckpoint, compact *provider.CompactResult) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.active[id].previous = c
	m.active[id].lastCompact = compact
}

func (m *Manager) Compacting(id string, attempt provider.CompactionAttempt) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.active[id].compaction = &attempt
}

func (op *operation) status(id string) provider.SessionStatus {
	s := provider.SessionStatus{ActiveRevision: op.revision, SessionID: id, LastCommitted: checkpoint.Copy(op.previous), Model: op.model, StartedAt: op.started, State: provider.SessionRecovering, LastCompaction: checkpoint.CopyCompact(op.lastCompact)}
	if op.compaction != nil {
		s.Compaction = new(*op.compaction)
		s.State = provider.SessionCompacting
		s.StartedAt = op.compaction.StartedAt
	}
	if op.bridge != nil {
		if op.steering != nil && op.ctx.Err() == nil {
			s.RunRef = new(op.ref)
		}
		s.State = provider.SessionRunning
		s.RunID = op.bridge.RunID()
		s.StartedAt = op.bridge.StartedAt()
		s.PendingToolCalls = op.bridge.PendingToolCalls()
		if s.PendingToolCalls > 0 {
			s.State = provider.SessionWaitingForTools
		}
	}
	if op.ctx.Err() != nil {
		s.State = provider.SessionCancelling
	}
	return s
}

// EnableSteering publishes an attempt only after native startup. Remove it
// before waiting for any in-flight submissions to finish.
func (m *Manager) EnableSteering(ref provider.RunRef, target provider.Steering) func() {
	m.mu.Lock()
	op := m.active[ref.SessionID]
	op.ref, op.steering = ref, target
	m.mu.Unlock()
	return func() { m.mu.Lock(); op.steering = nil; m.mu.Unlock() }
}

func (m *Manager) Steer(ctx context.Context, r provider.SteerRequest) (provider.SteerReceipt, error) {
	m.mu.Lock()
	op := m.active[r.Run.SessionID]
	var target provider.Steering
	if op != nil && op.ref == r.Run && op.ctx.Err() == nil {
		target = op.steering
	}
	m.mu.Unlock()
	if target == nil {
		return provider.SteerReceipt{AttemptID: r.Run.AttemptID, MessageID: r.MessageID, State: provider.SteerUnsent}, provider.ErrStaleRun
	}
	return target.Steer(ctx, r)
}

func validID(id string) bool { return strings.TrimSpace(id) != "" && utf8.ValidString(id) }

// Status reads the checkpoint outside the admission lock. If an entire run
// finished during the read, a pending marker could already be obsolete.
func (m *Manager) Status(ctx context.Context, id string, lookup func(string) (provider.SessionStatus, error)) (provider.SessionStatus, error) {
	if !validID(id) {
		return provider.SessionStatus{}, provider.ErrInvalidRequest
	}
	active, before, err := m.current(ctx, id)
	for active.State == "" && err == nil {
		s, readErr := lookup(id)
		if errors.Is(readErr, provider.ErrSessionNotFound) && m.sessions != nil {
			var c provider.SessionConfig
			c, readErr = m.sessions.read(id)
			if readErr == nil {
				s = provider.SessionStatus{SessionID: id, Model: c.Model, State: provider.SessionIdle}
			}
		}
		var after uint64
		active, after, err = m.current(ctx, id)
		if active.State == "" && err == nil && (s.State != provider.SessionRecoveryRequired || before == after) {
			return s, readErr
		}
		before = after
	}
	return active, err
}

func (m *Manager) current(ctx context.Context, id string) (provider.SessionStatus, uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return provider.SessionStatus{}, 0, err
	}
	select {
	case <-m.done:
		return provider.SessionStatus{}, 0, provider.ErrClosed
	default:
	}
	if op := m.active[id]; op != nil {
		return op.status(id), m.completed, nil
	}
	return provider.SessionStatus{}, m.completed, nil
}

func (m *Manager) Stats() provider.RuntimeStats {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := provider.RuntimeStats{ActiveRuns: len(m.active), MaxConcurrentRuns: m.limit, ShuttingDown: m.closing}
	for _, op := range m.active {
		if op.bridge != nil {
			s.PendingToolCalls += op.bridge.PendingToolCalls()
		}
	}
	return s
}

func (m *Manager) stop(force bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.closing {
		m.closing = true
		for _, r := range m.reads {
			r.cancel()
		}
		go func() {
			m.wg.Wait()
			m.closeErr = m.cleanup()
			close(m.done)
		}()
	}
	if force {
		for _, op := range m.active {
			op.cancel()
		}
	}
}

func (m *Manager) Shutdown(ctx context.Context) error {
	m.stop(false)
	select {
	case <-m.done:
		return m.closeErr
	case <-ctx.Done():
		select {
		case <-m.done:
			return m.closeErr
		default:
			m.stop(true)
			return ctx.Err()
		}
	}
}

func (m *Manager) Close() error {
	m.stop(true)
	<-m.done
	return m.closeErr
}
