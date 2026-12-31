package machines

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines/boat"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
)

//go:embed schema
var files embed.FS
var Schema = store.Schema{Module: "machines", Files: files}

type Hosts interface {
	Machine(id.Host) (link.Machine, error)
	Ready(id.Host) (generation int64, ok bool)
}

type provider interface {
	RunBuild(context.Context, string, string, string, map[string]string, func(string) error) error
	SaveSnapshot(context.Context, string, string, string) error
	Snapshot(context.Context, string) (boat.SavedSnapshot, error)
	DeleteSnapshot(context.Context, string) error
	Verify(context.Context, string) (string, error)
	SetKey(string)
	Allocate(context.Context, string, boat.Options, time.Time) (string, error)
	Installer(context.Context, string, string) (string, func(context.Context, string, []byte) ([]byte, error), error)
	Delete(context.Context, string, string, time.Time) error
	Inspect(context.Context, string, string) (boat.PowerStatus, error)
	Stop(context.Context, string, string) (boat.StopOperation, error)
	FreshResume(context.Context, string, string) (bool, error)
	Maintain(context.Context, string, string, bool, int) error
}

// A timed-out connection can belong to a sleeping sandbox. A failed
// wake is evidence of an outage only until the Host reconnects.
type wakeAttempt struct {
	generation int64
	host       id.Host
	ctx        context.Context
	cancel     context.CancelFunc
	failed     bool
}

type Service struct {
	keys  credentials
	boat  provider
	db    *store.DB
	log   *events.Log
	hosts Hosts

	life          context.Context
	cancel        context.CancelFunc
	workers       sync.WaitGroup
	handlers      Handlers
	bundled       string // verified bundled Host version, fixed at startup
	wake          chan struct{}
	templateWake  chan struct{}
	renewAfter    time.Duration
	cycles        map[id.Machine]*cycle
	powerProblems map[id.Machine]bool
	// Temporary leases, and mirrored durable holds for powered Machines.
	// SQLite is authoritative; Start restores these before workers run.
	mu       sync.RWMutex
	leases   map[id.Machine]int
	observed map[id.Machine]Health
	wakes    map[id.Machine]wakeAttempt
}

func New(db *store.DB, log *events.Log, hosts Hosts) *Service {
	return &Service{
		db: db, log: log, hosts: hosts, boat: boat.New(""),
		wakes: make(map[id.Machine]wakeAttempt), leases: make(map[id.Machine]int), cycles: make(map[id.Machine]*cycle),
		powerProblems: make(map[id.Machine]bool), renewAfter: 30 * time.Second, wake: make(chan struct{}, 1), templateWake: make(chan struct{}, 1),
	}
}

// Attach binds a registered Host to one Machine until removal.
func (s *Service) Attach(tx *store.Tx, host id.Host) (id.Machine, error) {
	m := id.New[id.Machine]()
	if err := s.AttachAt(tx, m, host); err != nil {
		return "", err
	}
	return m, nil
}

func (s *Service) Host(tx *store.Tx, m id.Machine) (id.Host, error) {
	var h id.Host
	err := tx.QueryRow(`SELECT host FROM machines WHERE id=? AND host IS NOT NULL AND state!='removing'`, m).Scan(&h)
	if errors.Is(err, sql.ErrNoRows) {
		return "", problem.NotFound.Errorf("no such Machine")
	}
	return h, err
}

func (s *Service) busy(m id.Machine) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.leases[m] > 0
}

type Lease struct {
	Machine            link.Machine
	Release            func()
	id                 id.Machine
	service            *Service
	token, environment string
	hostname           string
	host               id.Host
	generation         int64
}

// Ready checks the live binding, not merely connectivity. A reconnected
// Host can be online before its tools and network endpoints are installed.
func (l Lease) Ready() bool {
	_, ready := l.service.hosts.Ready(l.host)
	return ready && l.Machine.Info().Online
}

// Reconnect waits for the same Host under the caller's existing hold.
// A new Boat route retires the old Machine handle but not its network name.
func (l *Lease) Reconnect(ctx context.Context) error {
	if err := l.service.waitForHost(ctx, l.host); err != nil {
		return err
	}
	return l.bind()
}

func (l *Lease) bind() error {
	m, err := l.service.hosts.Machine(l.host)
	if err != nil {
		return err
	}
	if l.hostname != "" {
		m = networkMachine{Machine: m, hostname: l.hostname}
	}
	l.Machine = m
	return nil
}

// Acquire pins the binding through Release, not just for the life of ctx.
func (s *Service) Acquire(ctx context.Context, m id.Machine) (Lease, error) {
	return s.acquire(ctx, m, "", ordinary)
}

func (s *Service) AcquireReady(ctx context.Context, m id.Machine) (Lease, error) {
	return s.acquire(ctx, m, "", waitForReady)
}

// AcquireSetup allows just the saved setup attempt to run before attachment.
func (s *Service) AcquireSetup(ctx context.Context, m id.Machine, key string) (Lease, error) {
	return s.acquire(ctx, m, key, waitForReady)
}

// AcquireNetworkSource pins a live source during forwarding, including
// while a setup script runs. It is not a grant to launch ordinary work.
func (s *Service) AcquireNetworkSource(ctx context.Context, m id.Machine) (Lease, error) {
	return s.acquire(ctx, m, "", networkSource)
}

// AcquireSetupOutput allows diagnosis of a failed script, not a launch.
func (s *Service) AcquireSetupOutput(ctx context.Context, m id.Machine) (Lease, error) {
	return s.acquire(ctx, m, "", setupLog)
}

type leaseMode int

const (
	ordinary leaseMode = iota
	waitForReady
	networkSource
	setupLog
)

func (s *Service) acquire(ctx context.Context, m id.Machine, key string, mode leaseMode) (Lease, error) {
	for {
		l, err := s.tryAcquire(ctx, m, key, mode)
		if !errors.Is(err, errUpdating) {
			return l, err
		}
		if err = s.awaitUpdate(ctx, m); err != nil {
			return Lease{}, err
		}
	}
}

func (s *Service) tryAcquire(ctx context.Context, m id.Machine, key string, mode leaseMode) (Lease, error) {
	l := Lease{id: m, service: s}
	var wake bool
	err := s.db.Write(ctx, func(tx *store.Tx) error {
		var state State
		var attempt string
		var updating bool
		err := tx.QueryRow(`SELECT coalesce(host,''),generation,coalesce(token,''),coalesce(environment,''),coalesce(hostname,''),state,coalesce(setup_key,''),updating FROM machines WHERE id=?`, m).Scan(&l.host, &l.generation, &l.token, &l.environment, &l.hostname, &state, &attempt, &updating)
		if errors.Is(err, sql.ErrNoRows) || state == Removing {
			return problem.NotFound.Errorf("no such Machine")
		}
		if err != nil {
			return err
		}
		if state != Attached && !(state == SettingUp && (mode == setupLog || mode == networkSource || key != "" && key == attempt)) {
			return problem.Unavailable.Errorf("Machine is not ready")
		}
		if updating {
			return errUpdating
		}
		st := s.hostStatus(l.host)
		s.mu.Lock()
		defer s.mu.Unlock()
		if l.token != "" && (s.life == nil || s.life.Err() != nil) {
			return link.ErrUnavailable
		}
		// An idle sandbox can freeze an open connection or drop it entirely.
		// After Core restarts there may be no previous dial result yet.
		// Only the first lease can begin a wake, never a new live outage.
		if l.token != "" && (st.Problem == "host_timeout" || st.Problem == "connection" || st.Problem == "" && !st.Online) {
			current := s.wakes[m]
			if s.leases[m] == 0 {
				shared, cancel := context.WithCancel(s.life)
				current = wakeAttempt{generation: st.Generation, host: l.host, ctx: shared, cancel: cancel}
				s.wakes[m] = current
			}
			wake = current.host == l.host && !current.failed && current.generation == st.Generation
		}
		if explain(st.Problem) != "" && !wake {
			return problem.Unavailable.Errorf("Machine is not answering. %s", explain(st.Problem))
		}
		l.Release = s.holdLocked(m, l.token, l.environment)
		return nil
	})
	if err == nil && l.token != "" {
		err = s.waitForPower(ctx, m)
	}
	if err == nil && !wake && (mode == waitForReady || l.token != "" && mode != networkSource) {
		err = s.waitForHost(ctx, l.host)
		if errors.Is(err, errUpdating) && l.token == "" {
			err = problem.Unavailable.Errorf("This computer needs a Host update")
		}
	}
	if err == nil {
		err = l.bind()
	}
	if err == nil && !l.Ready() {
		err = link.ErrOffline
	}
	if err != nil {
		if l.Release != nil {
			l.Release()
		}
		return Lease{}, err
	}
	return l, nil
}

func (s *Service) waitForHost(ctx context.Context, h id.Host) error {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	return s.awaitHost(ctx, h)
}

func (s *Service) awaitHost(ctx context.Context, h id.Host) error {
	if _, ready := s.hosts.Ready(h); ready {
		return nil
	}
	if s.hostStatus(h).Problem == hosts.Outdated {
		return errUpdating
	}
	if refresh, ok := s.hosts.(interface{ Refresh(id.Host) error }); ok {
		_ = refresh.Refresh(h)
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
		if _, ready := s.hosts.Ready(h); ready {
			return nil
		}
		if s.hostStatus(h).Problem == hosts.Outdated {
			return errUpdating
		}
	}
}

// HoldCommand checks the binding again and records the hold in the same
// transaction that creates the command. The caller still releases the Lease.
func (l Lease) HoldCommand(tx *store.Tx) error {
	r, err := tx.Exec(`UPDATE machines SET command_holds=command_holds+1 WHERE id=? AND generation=? AND NOT updating`, l.id, l.generation)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return problem.Conflict.Errorf("the Machine changed")
	}
	if l.token != "" {
		// Transfer power to the durable hold before releasing this temporary one.
		tx.AfterCommit(func() {
			s := l.service
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.life.Err() == nil {
				s.holdLocked(l.id, l.token, l.environment)
			}
		})
	}
	return nil
}

// ReleaseCommand runs only in the transaction recording a terminal result.
func (s *Service) ReleaseCommand(tx *store.Tx, m id.Machine) error {
	var managed bool
	err := tx.QueryRow(`UPDATE machines SET command_holds=command_holds-1 WHERE id=? RETURNING token IS NOT NULL`, m).Scan(&managed)
	if err != nil {
		return err
	}
	if managed {
		tx.AfterCommit(func() { s.release(m) })
	}
	return nil
}

// CommandHost is for observation only. The command already holds the Machine.
func (s *Service) CommandHost(ctx context.Context, m id.Machine) (link.Machine, error) {
	var host id.Host
	err := s.db.Read(ctx, func(tx *store.Tx) error {
		var err error
		host, err = s.Host(tx, m)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.hosts.Machine(host)
}
