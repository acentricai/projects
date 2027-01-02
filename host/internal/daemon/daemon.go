//go:build darwin || linux

// Package daemon implements machine operations on the local host. The commands
// API is independent of any particular client connection or network protocol.
package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	machines "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
)

// Daemon runs machine operations locally. It can be shared by concurrent
// callers. Call Close to end its interactive sessions on shutdown.
type Daemon struct {
	root      string
	folder    string
	binary    string
	info      machines.Info
	identity  *identity.Identity
	closed    atomic.Bool
	probing   atomic.Bool
	terminals terminalSet
	ports     portAccess
	endpoints endpointSet

	supervisors sync.Map     // job -> done channel, until the child is reaped
	keep        atomic.Int64 // Command retention in nanoseconds. Zero keeps every record.
	stop        chan struct{}
	stopOnce    sync.Once
	swept       chan struct{}
}

var _ machines.Machine = (*Daemon)(nil)

// OpenEmbedded runs the command supervisor with the current executable. Its
// main function must call RunHelper before starting the application.
func OpenEmbedded(stateDir string) (*Daemon, error) {
	path, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return Open(stateDir, path)
}

// Identity is for the local application. Trust administration is deliberately
// absent from the remote Machine interface.
func (d *Daemon) Identity() *identity.Identity { return d.identity }

// Open uses a private state directory for identity, trust and command state.
// The binary must dispatch its own child processes with RunHelper.
func Open(stateDir, binary string) (*Daemon, error) {
	if stateDir == "" || binary == "" {
		return nil, fmt.Errorf("%w: state directory and executable required", machines.ErrInvalid)
	}
	root, err := filepath.Abs(filepath.Join(stateDir, "commands"))
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	path, err := filepath.Abs(binary)
	if err != nil {
		return nil, err
	}
	local, err := identity.Open(filepath.Dir(root))
	if err != nil {
		return nil, err
	}
	d := &Daemon{root: root, binary: path, info: localInfo(local.Peer().MachineID()), identity: local, stop: make(chan struct{}), swept: make(chan struct{})}
	d.keep.Store(int64(DefaultCommandRetention))
	go d.sweep(sweepDelay, sweepInterval)
	return d, nil
}

// Close marks the daemon offline and ends all PTYs. Durable commands continue.
func (d *Daemon) Close() error {
	ts := &d.terminals
	ts.mu.Lock()
	d.closed.Store(true)
	sessions := make([]*session, 0, len(ts.byID))
	for _, s := range ts.byID {
		s.shutdown()
		sessions = append(sessions, s)
	}
	ts.mu.Unlock()
	d.endpoints.close()
	for _, s := range sessions {
		<-s.done
	}
	d.stopOnce.Do(func() { close(d.stop) })
	<-d.swept
	return nil
}
