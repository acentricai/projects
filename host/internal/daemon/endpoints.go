//go:build darwin || linux

package daemon

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sync"

	m "github.com/acentricai/projects/internal/link"
)

var _ m.EndpointHost = (*Daemon)(nil)

// Endpoints share one private directory per running daemon.
type endpointSet struct {
	mu     sync.Mutex
	dir    string
	byName map[string]*endpoint
}

type endpoint struct {
	net.Listener
	set  *endpointSet
	name string
}

// Listen binds <private directory>/<name>.sock for processes on this machine.
// The newest listener for a name wins, so a client that reconnects never
// waits for its previous session to be noticed as lost.
func (d *Daemon) Listen(ctx context.Context, name string) (net.Listener, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := m.ValidateEndpoint(name); err != nil {
		return nil, err
	}
	es := &d.endpoints
	es.mu.Lock()
	defer es.mu.Unlock()
	if d.closed.Load() {
		return nil, m.ErrOffline
	}
	if es.dir == "" {
		// A short private path fits sockaddr_un even with a long state directory.
		dir, err := os.MkdirTemp("/tmp", "host-endpoints-")
		if err != nil {
			return nil, err
		}
		es.dir, es.byName = dir, make(map[string]*endpoint)
	}
	// Closing unlinks the old socket. Bind the new one only afterwards.
	if old := es.byName[name]; old != nil {
		old.Listener.Close()
		delete(es.byName, name)
	}
	ln, err := net.Listen("unix", filepath.Join(es.dir, name+".sock"))
	if err != nil {
		return nil, err
	}
	e := &endpoint{Listener: ln, set: es, name: name}
	es.byName[name] = e
	return e, nil
}

// Close unlinks the socket before it gives up the name. A listener that
// follows would otherwise find the old socket still bound.
func (e *endpoint) Close() error {
	e.set.mu.Lock()
	defer e.set.mu.Unlock()
	if e.set.byName[e.name] == e {
		delete(e.set.byName, e.name)
	}
	return e.Listener.Close()
}

func (es *endpointSet) close() {
	es.mu.Lock()
	defer es.mu.Unlock()
	for _, e := range es.byName {
		e.Listener.Close()
	}
	es.byName = nil
	if es.dir != "" {
		os.RemoveAll(es.dir)
		es.dir = ""
	}
}
