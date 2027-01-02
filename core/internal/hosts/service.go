package hosts

import (
	"context"
	"errors"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/remote"
	"github.com/acentricai/projects/internal/link/transport"
)

type Endpoints struct {
	Tools   func(context.Context, id.Host, net.Listener) error
	Network func(context.Context, id.Host, net.Listener) error
}

type Service struct {
	db        *store.DB
	key       *identity.Identity
	ctx       context.Context
	cancel    context.CancelFunc
	endpoints Endpoints
	changed   chan struct{}
	pending   chan struct{}
	tasks     sync.WaitGroup
	reconcile sync.Mutex // serializes registry snapshots; never taken by readers
	mu        sync.RWMutex
	live      map[id.Host]*binding
	pace      dialPace
}

type binding struct {
	machine        *remote.ManagedMachine
	dials          *hostDials
	epoch          string
	reverse        bool
	cancel         context.CancelFunc
	tools, network atomic.Uint64
}

// New runs under store.Open's exclusive state lock. Only the signing identity
// lives outside SQLite; no route or pin is restored from local files.
func New(db *store.DB, dir string) (*Service, error) {
	key, err := identity.Open(dir)
	if err != nil {
		return nil, err
	}
	return &Service{
		db: db, key: key, pace: dialPace{turn: make(chan struct{}, 1)},
		changed: make(chan struct{}, 1), pending: make(chan struct{}, 32), live: make(map[id.Host]*binding),
	}, nil
}
func (s *Service) PublicKey() link.PublicKey { return s.key.Peer().PublicKey }

// ConnectionIdentity uses Core’s normal signing identity, with only the
// connection trusted by the launcher. It does not enroll a Host.
func (s *Service) ConnectionIdentity(key link.PublicKey) (*identity.Identity, link.MachineID, error) {
	peer, err := identity.PeerFromKey(key)
	if err != nil {
		return nil, "", problem.Invalid.Errorf("invalid connection public key")
	}
	pin := identity.TrustedMachine{ID: peer.MachineID(), TrustedPeer: identity.TrustedPeer{Peer: peer}}
	return s.key.WithMachinePin(func(context.Context) (identity.TrustedMachine, error) { return pin, nil }), pin.ID, nil
}

// Start restores pins before returning. An offline Host does not delay others.
func (s *Service) Start(ctx context.Context, e Endpoints) error {
	if s.ctx != nil || e.Tools == nil {
		return errors.New("Host service requires one start and a tools handler")
	}
	s.ctx, s.cancel = context.WithCancel(ctx)
	s.endpoints = e
	// A lost initial installer cannot be resumed after a Core crash. The
	// client rolls back locally. Never keep its temporary callback pin.
	if err := s.db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM hosts WHERE installing IS NOT NULL`)
		return err
	}); err != nil {
		s.cancel()
		return err
	}
	if err := s.sync(); err != nil {
		s.Close()
		return err
	}
	s.tasks.Go(func() {
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-s.changed:
			}
			if err := s.sync(); err != nil {
				select {
				case <-s.ctx.Done():
					return
				case <-time.After(time.Second):
					s.wake()
				}
			}
		}
	})
	return nil
}

func (s *Service) wake() {
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

func (s *Service) sync() error {
	s.reconcile.Lock()
	defer s.reconcile.Unlock()
	records, err := s.records(s.ctx)
	if err != nil {
		return err
	}
	var retired []*binding
	s.mu.Lock()
	for host, b := range s.live {
		if records[host].epoch == b.epoch {
			delete(records, host)
			continue
		}
		delete(s.live, host)
		retired = append(retired, b)
	}
	s.mu.Unlock()
	for _, b := range retired {
		b.close()
	}
	for host, r := range records {
		ctx, cancel := context.WithCancel(s.ctx)
		var dial remote.Dialer
		var dials *hostDials
		if r.endpoint != "" {
			dials = s.pace.forHost(host)
			dial = func(ctx context.Context) (net.Conn, error) { return dials.connect(ctx, r.endpoint) }
		}
		m, err := remote.Track(ctx, s.scope(r), r.peer, r.state, s.persist(r), dial)
		if err != nil {
			cancel()
			return err
		}
		b := &binding{machine: m, dials: dials, epoch: r.epoch, cancel: cancel, reverse: dial == nil}
		s.mu.Lock()
		s.live[host] = b
		s.mu.Unlock()
		s.tasks.Go(func() { s.serve(ctx, host, b, "tools", s.endpoints.Tools) })
		if s.endpoints.Network != nil {
			s.tasks.Go(func() { s.serve(ctx, host, b, "network", s.endpoints.Network) })
		}
	}
	return nil
}

func (b *binding) close() { b.cancel(); b.machine.Close() }

func (s *Service) Close() {
	s.cancel()
	s.reconcile.Lock()
	s.mu.Lock()
	live := s.live
	s.live = nil
	s.mu.Unlock()
	s.reconcile.Unlock()
	for _, b := range live {
		b.close()
	}
	s.tasks.Wait()
}

// Revoke removes trust durably before retiring sessions (the former SDK
// RevokeMachine operation). There is no separate route or pin to clean up.
func (s *Service) Revoke(ctx context.Context, host id.Host) error {
	err := s.db.Write(ctx, func(tx *store.Tx) error {
		return s.Disconnect(tx, host)
	})
	if err != nil {
		return err
	}
	fault.Point("hosts/revoke/committed")
	return s.sync()
}

func (s *Service) binding(host id.Host) *binding {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.live[host]
}

// Machine follows reconnects. Only revocation or a route replacement retires it.
func (s *Service) Machine(host id.Host) (link.Machine, error) {
	if b := s.binding(host); b != nil {
		return b.machine, nil
	}
	return nil, problem.NotFound.Errorf("no such Host")
}

func (s *Service) Ready(host id.Host) (int64, bool) {
	st, _ := s.Status(host)
	return st.Generation, st.Ready
}

type Status struct {
	ID               id.Host
	Online, Ready    bool
	Generation       int64
	Version, Problem string
}

// Outdated is the Status.Problem of a Host that is too old to connect. It has to be
// installed again.
const Outdated = "outdated"

func (s *Service) Status(host id.Host) (Status, error) {
	b := s.binding(host)
	if b == nil {
		return Status{}, problem.NotFound.Errorf("no such Host")
	}
	snap := b.machine.Status()
	st := Status{ID: host, Online: snap.Info.Online, Generation: int64(snap.Generation)}
	if st.Online {
		st.Version, _ = strings.CutPrefix(snap.Info.DaemonVersion, "host/")
	}
	var protocol *transport.UnsupportedProtocol
	switch {
	case snap.TimedOut:
		st.Problem = "host_timeout"
	case snap.ProcessBlocked:
		st.Problem = "process_start"
	case snap.StorageError != nil:
		st.Problem = "storage"
	case !st.Online && errors.As(snap.LastError, &protocol):
		st.Problem = Outdated
	case !st.Online && snap.LastError != nil:
		st.Problem = "connection"
	case !st.Online:
	case snap.Generation == 0 || b.tools.Load() != snap.Generation:
		st.Problem = "tools_endpoint"
	case s.endpoints.Network != nil && b.network.Load() != snap.Generation:
		st.Problem = "network_endpoint"
	default:
		st.Ready = true
	}
	return st, nil
}

func (s *Service) List() []Status {
	s.mu.RLock()
	ids := slices.Sorted(maps.Keys(s.live))
	s.mu.RUnlock()
	var all []Status
	for _, host := range ids {
		if st, err := s.Status(host); err == nil {
			all = append(all, st)
		}
	}
	return all
}
func (s *Service) serve(ctx context.Context, host id.Host, b *binding, name string, serve func(context.Context, id.Host, net.Listener) error) {
	ready := &b.tools
	if name == "network" {
		ready = &b.network
	}
	m := b.machine
	for m.WaitOnline(ctx) == nil {
		gen := m.Status().Generation
		setup, cancel := context.WithTimeout(ctx, 10*time.Second)
		ln, err := m.Listen(setup, name)
		cancel()
		if err == nil {
			if st := m.Status(); st.Info.Online && st.Generation == gen && ctx.Err() == nil {
				ready.Store(gen)
				_ = serve(ctx, host, ln)
				ready.Store(0)
			}
			ln.Close()
		}
		// Listen is session-scoped. Disconnect closes the listener. Avoid
		// spinning if setup fails while the underlying session is still up.
		select {
		case <-ctx.Done():
			return
		case <-m.Done():
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
}
