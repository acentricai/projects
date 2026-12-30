package remote

import (
	"context"
	"sync"

	m "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
)

// Status is a point-in-time snapshot. Changed closes on the next update.
// Read Status again after it closes. Generation increases when a different
// session becomes active, including after reconnecting on the same route.
type Status struct {
	Info                     m.Info
	TimedOut, ProcessBlocked bool
	Generation               uint64
	PendingStops             int
	StorageError             error
	LastError                error // Most recent connection failure while offline.
	Changed                  <-chan struct{}
}

// ManagedMachine implements Machine across session changes. Operations stay
// on their original session except for resumable command reads and stops.
type ManagedMachine struct {
	machineAPI
	ctx     context.Context
	cancel  context.CancelFunc
	local   *identity.Identity
	id      m.MachineID
	pin     identity.Peer
	dial    Dialer
	done    chan struct{}
	persist func(context.Context, State) error
	stateMu sync.Mutex
	state   State
	stops   []m.CommandID
	stopMu  sync.Mutex

	installMu sync.Mutex
	mu        sync.Mutex
	selected  *Client
	status    Status
	changed   chan struct{}
	refresh   chan struct{}
	workers   sync.WaitGroup
}

var _ m.Machine = (*ManagedMachine)(nil)

// Refresh asks each route to probe its session or skip the current retry
// delay, for example after network changes or wake. It never replays a job.
func (h *ManagedMachine) Refresh() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.refresh != nil {
		close(h.refresh)
	}
	h.refresh = make(chan struct{})
}

func (h *ManagedMachine) refreshSignal() <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.refresh
}

func (h *ManagedMachine) Info() m.Info { return h.Status().Info }

func (h *ManagedMachine) Status() Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	status := h.status
	status.Changed = h.changed
	return status
}

func (h *ManagedMachine) client() *Client {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ctx.Err() != nil {
		return nil
	}
	return h.selected
}

// WaitOnline waits for any authenticated route. Canceling the wait leaves
// the machine tracked and does not cancel background connection attempts.
func (h *ManagedMachine) WaitOnline(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if h.ctx.Err() != nil {
			return m.ErrOffline
		}
		s := h.Status()
		if s.Info.Online {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-h.ctx.Done():
			return m.ErrOffline
		case <-s.Changed:
		}
	}
}

// Done closes on permanent shutdown, not a transient disconnect.
func (h *ManagedMachine) Done() <-chan struct{} { return h.done }

// Close stops tracking this machine and waits for its sessions to end.
func (h *ManagedMachine) Close() error {
	h.cancel()
	<-h.done
	return nil
}

func (h *ManagedMachine) offlineLocked(err error) {
	h.selected = nil
	h.status.Info.Online = false
	h.status.LastError = err
	h.notifyLocked()
}

func (h *ManagedMachine) notifyLocked() {
	close(h.changed)
	h.changed = make(chan struct{})
}

// A late disconnect can only remove the session it belongs to.
func (h *ManagedMachine) install(c *Client) bool {
	if c.Info().ID != h.id || c.session.Peer().ID != h.pin.ID || c.session.LocalPeerID() != h.local.Peer().ID {
		return false
	}
	// The writer may ask for Status while holding a transaction. Serialize
	// competing handoffs, but never take that writer lock under h.mu.
	h.installMu.Lock()
	defer h.installMu.Unlock()
	if old := h.client(); old != nil && old.Info().Online {
		return false
	}
	if h.ctx.Err() != nil || !c.Info().Online {
		return false
	}
	info := c.Info()
	previous := h.Status().Info
	info.Online = previous.Online
	var storageErr error
	if info != previous {
		storageErr = h.save(h.ctx, func(e *State) { e.Info = info })
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ctx.Err() != nil || !c.Info().Online {
		return false
	}
	if info != previous {
		h.status.StorageError = storageErr
	}
	h.selected = c
	h.status.Info = c.Info()
	h.status.LastError = nil
	h.status.TimedOut, h.status.ProcessBlocked = false, false
	h.status.Generation++
	h.notifyLocked()
	h.workers.Go(func() {
		timeout := h.monitor(c)
		h.mu.Lock()
		if h.selected == c {
			h.status.TimedOut = timeout
			h.status.ProcessBlocked = false
			h.offlineLocked(m.ErrOffline)
		}
		h.mu.Unlock()
		c.Close()
	})
	return true
}
