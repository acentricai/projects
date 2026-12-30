package remote

import (
	"context"
	"math/rand/v2"
	"time"

	m "github.com/acentricai/projects/internal/link"
)

const (
	initialBackoff   = 500 * time.Millisecond
	maxBackoff       = 30 * time.Second
	stableConnection = 30 * time.Second
	probeInterval    = 15 * time.Second
	probeTimeout     = 5 * time.Second
)

type backoff struct{ ceiling time.Duration }

// Exponential growth with jitter prevents a fleet from reconnecting in
// lockstep. A short-lived connection doesn't reset a flapping route.
func (b *backoff) next() time.Duration {
	if b.ceiling == 0 {
		b.ceiling = initialBackoff
	} else {
		b.ceiling = min(maxBackoff, 2*b.ceiling)
	}
	half := b.ceiling / 2
	return half + rand.N(half)
}

func (b *backoff) resetIfStable(start time.Time) {
	if time.Since(start) >= stableConnection {
		*b = backoff{}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (h *ManagedMachine) run() {
	defer close(h.done)
	if h.dial != nil {
		h.workers.Go(h.maintain)
	}
	h.workers.Go(h.flushStops)
	<-h.ctx.Done()
	// Synchronize with a reverse handoff which may have just installed a
	// session. No new session can be installed after cancellation.
	h.mu.Lock()
	h.offlineLocked(m.ErrOffline)
	h.mu.Unlock()
	h.workers.Wait()
	// Wait for an offline StopCommand already updating the registry.
	h.stopMu.Lock()
	h.stopMu.Unlock()
}

func (h *ManagedMachine) maintain() {
	var retry backoff
	for h.ctx.Err() == nil {
		status := h.Status()
		if status.Info.Online {
			select {
			case <-h.ctx.Done():
				return
			case <-status.Changed:
				continue
			}
		}
		refresh := h.refreshSignal()
		c, err := h.connect()
		if err == nil && !h.install(c) {
			c.Close()
			err = m.ErrDenied
		}
		if err != nil {
			h.mu.Lock()
			if h.selected == nil {
				h.offlineLocked(err)
			}
			h.mu.Unlock()
		} else {
			start := time.Now()
			select {
			case <-h.ctx.Done():
				return
			case <-c.Done():
			}
			retry.resetIfStable(start)
		}
		select {
		case <-h.ctx.Done():
			return
		case <-refresh:
			retry = backoff{}
		case <-time.After(retry.next()):
		}
	}
}

// Probe end to end, including the Host daemon.
func (h *ManagedMachine) monitor(c *Client) {
	ticker := time.NewTicker(probeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-c.Done():
			return
		case <-ticker.C:
		case <-h.refreshSignal():
		}
		ctx, cancel := context.WithTimeout(h.ctx, probeTimeout)
		info, err := call[m.Info](ctx, &c.machineAPI, request{Op: "info"})
		cancel()
		if err != nil || !info.Online || info.ID != h.id {
			return
		}
	}
}
