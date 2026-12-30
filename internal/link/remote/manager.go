// Package remote carries Machine calls over authenticated sessions and
// reconnects without replaying submissions.
package remote

import (
	"context"
	"errors"
	"net"
	"slices"
	"time"

	m "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/transport"
)

// State belongs to a single enrollment and survives route changes.
type State struct {
	Info  m.Info
	Stops []m.CommandID
}

// Dialer opens one WebSocket byte stream. Its context bounds setup only.
type Dialer func(context.Context) (net.Conn, error)

// Track starts one worker per enrollment. Core owns the registry and the
// pin; it supplies a dialer for Boat and passes incoming connections to
// Accept for other Hosts. No listener or dial may authorize a Host itself.
func Track(parent context.Context, local *identity.Identity, peer identity.Peer, state State, persist func(context.Context, State) error, dial Dialer) (*ManagedMachine, error) {
	if err := parent.Err(); err != nil {
		return nil, err
	}
	if local.Peer().Validate() != nil || peer.Validate() != nil || peer.MachineID() != state.Info.ID || persist == nil {
		return nil, m.ErrInvalid
	}
	for _, id := range state.Stops {
		if id.Validate() != nil {
			return nil, m.ErrInvalid
		}
	}
	ctx, cancel := context.WithCancel(parent)
	state.Info.Online = false
	h := &ManagedMachine{ctx: ctx, cancel: cancel, local: local, pin: peer, id: state.Info.ID, dial: dial,
		done: make(chan struct{}), changed: make(chan struct{}), refresh: make(chan struct{}),
		status: Status{Info: state.Info, PendingStops: len(state.Stops)}, state: state, persist: persist, stops: slices.Clone(state.Stops)}
	h.resolve = h.client
	go h.run()
	return h, nil
}

func (h *ManagedMachine) save(ctx context.Context, change func(*State)) error {
	h.stateMu.Lock()
	defer h.stateMu.Unlock()
	state := h.state
	state.Stops = slices.Clone(state.Stops)
	change(&state)
	state.Info.Online = false
	if err := h.persist(ctx, state); err != nil {
		return err
	}
	h.state = state
	return nil
}

const setupTimeout = 10 * time.Second

func (h *ManagedMachine) connect() (*Client, error) {
	ctx, cancel := context.WithTimeout(h.ctx, setupTimeout)
	defer cancel()
	if err := h.local.VerifyMachine(ctx, h.id, h.pin.PublicKey); err != nil {
		return nil, err
	}
	conn, err := h.dial(ctx)
	if err != nil {
		return nil, err
	}
	session, err := transport.EarlyClient(ctx, conn, h.local, h.id)
	if err != nil {
		return nil, err
	}
	return NewClient(ctx, session)
}

// Accept takes ownership of an incoming WebSocket stream, including on failure.
func (h *ManagedMachine) Accept(conn net.Conn) error {
	if h.dial != nil {
		conn.Close()
		return m.ErrDenied
	}
	ctx, cancel := context.WithTimeout(h.ctx, setupTimeout)
	defer cancel()
	session, err := transport.ReverseClient(ctx, conn, h.local)
	if err != nil {
		var unsupported *transport.UnsupportedProtocol
		if errors.As(err, &unsupported) && unsupported.Host == h.id {
			h.mu.Lock()
			if h.selected == nil {
				h.offlineLocked(err)
			}
			h.mu.Unlock()
		}
		return err
	}
	c, err := NewClient(ctx, session)
	if err != nil {
		return err
	}
	if !h.install(c) {
		c.Close()
		return m.ErrDenied
	}
	return nil
}
