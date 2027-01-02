//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"slices"
	"sync"
	"syscall"

	machines "github.com/acentricai/projects/internal/link"
)

var _ machines.Ports = (*Daemon)(nil)

type portAccess struct {
	mu        sync.RWMutex
	listeners map[uint16]int // The daemon's own, see ReserveControlPort.
}

func (p *portAccess) control() []uint16 {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return slices.Collect(maps.Keys(p.listeners))
}

// ReserveControlPort hides a live control listener and denies loopback dials
// to it. Call the returned function on shutdown.
// Several listeners can share a port number on different addresses.
func (d *Daemon) ReserveControlPort(port uint16) (release func(), err error) {
	if err := machines.ValidatePort(port); err != nil {
		return nil, err
	}
	p := &d.ports
	p.mu.Lock()
	if p.listeners == nil {
		p.listeners = make(map[uint16]int)
	}
	p.listeners[port]++
	p.mu.Unlock()
	return sync.OnceFunc(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.listeners[port]--
		if p.listeners[port] == 0 {
			delete(p.listeners, port)
		}
	}), nil
}

// ListPorts uses the OS listener table. It never probes a service.
func (d *Daemon) ListPorts(ctx context.Context) ([]machines.Port, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ports, err := listeningPorts(ctx)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("%w: list TCP listeners: %w", machines.ErrUnavailable, err)
	}
	list := visiblePorts(ports, d.ports.control())
	d.tagPorts(list)
	if d.folder != "" {
		list = slices.DeleteFunc(list, func(p machines.Port) bool { return p.Command == "" && p.Terminal == "" })
	}
	return list, nil
}

var loopback4 = netip.MustParseAddr("127.0.0.1")

func visiblePorts(ports []machines.Port, control []uint16) []machines.Port {
	// Only include sockets that can answer one of our two fixed destinations.
	list := make([]machines.Port, 0, len(ports))
	for _, p := range ports {
		p.Address = p.Address.Unmap()
		if p.Number == 0 || slices.Contains(control, p.Number) {
			continue
		}
		if p.Address.IsUnspecified() || p.Address == loopback4 || p.Address == netip.IPv6Loopback() {
			list = append(list, p)
		}
	}
	slices.SortFunc(list, func(a, b machines.Port) int {
		if a.Number != b.Number {
			return int(a.Number) - int(b.Number)
		}
		if c := a.Address.Compare(b.Address); c != 0 {
			return c
		}
		// Prefer a known owner for shared or inherited sockets.
		if (a.PID == 0) != (b.PID == 0) {
			if a.PID == 0 {
				return 1
			}
			return -1
		}
		return a.PID - b.PID
	})
	return slices.CompactFunc(list, func(a, b machines.Port) bool { return a.Number == b.Number && a.Address == b.Address })
}

// DialLoopback uses literal addresses. Neither DNS nor discovery results can
// redirect a request to another host.
func (d *Daemon) DialLoopback(ctx context.Context, port uint16) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := machines.ValidatePort(port); err != nil {
		return nil, err
	}
	if slices.Contains(d.ports.control(), port) {
		return nil, fmt.Errorf("%w: loopback port %d", machines.ErrDenied, port)
	}
	var dialer net.Dialer
	var failures []error
	for _, addr := range []netip.Addr{loopback4, netip.IPv6Loopback()} {
		conn, err := dialer.DialContext(ctx, "tcp", netip.AddrPortFrom(addr, port).String())
		if err == nil {
			return conn, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		failures = append(failures, err)
	}
	cause := errors.Join(failures...)
	kind := machines.ErrUnavailable
	if errors.Is(cause, syscall.ECONNREFUSED) {
		kind = machines.ErrNotFound
	}
	return nil, fmt.Errorf("%w: %w", kind, cause)
}
