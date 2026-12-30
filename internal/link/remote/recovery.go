package remote

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	m "github.com/acentricai/projects/internal/link"
)

// StopCommand tries the live session first. Offline, success means the
// idempotent request has been queued. Only command IDs are stored.
func (h *ManagedMachine) StopCommand(ctx context.Context, id m.CommandID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	if !utf8.ValidString(string(id)) {
		return invalid("command ID must be UTF-8")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if c := h.client(); c != nil {
		err := c.StopCommand(ctx, id)
		if !errors.Is(err, m.ErrOffline) {
			return err
		}
	}
	h.stopMu.Lock()
	defer h.stopMu.Unlock()
	if h.ctx.Err() != nil {
		return m.ErrOffline
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(h.ctx, cancel)
	defer stop()
	if err := ctx.Err(); err != nil {
		return err
	}
	if slices.Contains(h.stops, id) {
		return nil
	}
	if err := h.local.VerifyMachine(ctx, h.id, h.pin.PublicKey); err != nil {
		return err
	}
	err := h.save(ctx, func(e *State) {
		if !slices.Contains(e.Stops, id) {
			e.Stops = append(e.Stops, id)
		}
	})
	if err != nil {
		return err
	}
	h.stops = append(h.stops, id)
	h.stopStatus(nil)
	return nil
}

func (h *ManagedMachine) stopStatus(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.status.PendingStops = len(h.stops)
	h.status.StorageError = err
	h.notifyLocked()
}

func (h *ManagedMachine) flushStops() {
	var retry backoff
	for h.ctx.Err() == nil {
		status := h.Status()
		if !status.Info.Online || status.PendingStops == 0 {
			select {
			case <-status.Changed:
				continue
			case <-h.ctx.Done():
				return
			}
		}
		c := h.client()
		if c == nil {
			continue
		}
		h.stopMu.Lock()
		id := h.stops[0]
		h.stopMu.Unlock()
		ctx, cancel := context.WithTimeout(h.ctx, 5*time.Second)
		err := c.StopCommand(ctx, id)
		cancel()
		// A missing record is final. Never target a future execution that
		// happens to reuse the same ID.
		if err == nil || errors.Is(err, m.ErrNotFound) {
			h.stopMu.Lock()
			err = h.save(h.ctx, func(e *State) {
				e.Stops = slices.DeleteFunc(e.Stops, func(other m.CommandID) bool { return other == id })
			})
			if err == nil {
				h.stops = slices.Delete(h.stops, 0, 1)
			}
			h.stopStatus(err)
			h.stopMu.Unlock()
		}
		if err != nil {
			sleep(h.ctx, retry.next())
		} else {
			retry = backoff{}
		}
	}
}

// replacement waits for a different live session without retrying a request
// on the same connection. Closing a reader or the handle interrupts the wait.
func (h *ManagedMachine) replacement(ctx context.Context, old *Client) (*Client, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		h.mu.Lock()
		current, changed := h.selected, h.changed
		h.mu.Unlock()
		if h.ctx.Err() != nil {
			return nil, m.ErrOffline
		}
		if current != nil && current != old && current.Info().Online {
			return current, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-h.ctx.Done():
			return nil, m.ErrOffline
		case <-changed:
		}
	}
}

// WaitCommand resumes an interrupted wait within its original time budget.
// A zero-duration poll never waits for connectivity.
func (h *ManagedMachine) WaitCommand(ctx context.Context, id m.CommandID, wait time.Duration) (m.Command, error) {
	if wait <= 0 {
		return h.machineAPI.WaitCommand(ctx, id, wait)
	}
	if err := id.Validate(); err != nil {
		return m.Command{}, err
	}
	deadline := time.Now().Add(wait)
	waiting, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var old *Client
	for {
		c, err := h.replacement(waiting, old)
		if err != nil {
			if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
				err = m.ErrOffline
			}
			return m.Command{}, err
		}
		cmd, err := c.WaitCommand(ctx, id, max(0, time.Until(deadline)))
		if !errors.Is(err, m.ErrOffline) || c.Info().Online {
			return cmd, err
		}
		old = c
	}
}

// OpenOutput resumes a live follower at the exact byte offset delivered to
// its caller. A snapshot keeps its original boundary on the first session.
func (h *ManagedMachine) OpenOutput(ctx context.Context, id m.CommandID, opts m.OutputOptions) (io.ReadCloser, error) {
	if !opts.Follow {
		return h.machineAPI.OpenOutput(ctx, id, opts)
	}
	ctx, cancel := context.WithCancel(ctx)
	c := h.client()
	if c == nil {
		cancel()
		return nil, m.ErrOffline
	}
	r, err := c.OpenOutput(ctx, id, opts)
	if err != nil {
		cancel()
		return nil, err
	}
	return &follower{ctx: ctx, cancel: cancel, h: h, c: c, id: id, opts: opts, reader: r}, nil
}

type follower struct {
	ctx    context.Context
	cancel context.CancelFunc
	h      *ManagedMachine
	c      *Client
	id     m.CommandID
	opts   m.OutputOptions
	mu     sync.Mutex
	reader io.ReadCloser
	err    error
}

func (f *follower) Read(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return 0, f.err
	}
	for {
		if err := f.ctx.Err(); err != nil {
			return 0, err
		}
		if f.reader == nil {
			c, err := f.h.replacement(f.ctx, f.c)
			if err != nil {
				return 0, err
			}
			f.c = c
			f.reader, err = c.OpenOutput(f.ctx, f.id, f.opts)
			if err != nil {
				if errors.Is(err, m.ErrOffline) && !c.Info().Online {
					continue
				}
				f.err = err
				return 0, err
			}
		}
		n, err := f.reader.Read(p)
		f.opts.Offset += int64(n)
		if !errors.Is(err, m.ErrOffline) || f.c.Info().Online {
			return n, err
		}
		f.reader.Close()
		f.reader = nil
		if n > 0 {
			return n, nil
		}
	}
}

func (f *follower) Close() error {
	f.cancel()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reader != nil {
		return f.reader.Close()
	}
	return nil
}
