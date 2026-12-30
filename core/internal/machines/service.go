package machines

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/events"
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
	Verify(context.Context, string) (string, error)
	SetKey(string)
}

type Service struct {
	keys  credentials
	boat  provider
	db    *store.DB
	log   *events.Log
	hosts Hosts

	// Only temporary leases live here. A command takes a durable hold in
	// its dispatch transaction, so removal is safe even before recovery runs.
	mu     sync.Mutex
	leases map[id.Machine]int
}

func New(db *store.DB, log *events.Log, hosts Hosts) *Service {
	return &Service{db: db, log: log, hosts: hosts, boat: boat.New(""), leases: make(map[id.Machine]int)}
}

// Attach binds a registered Host to one Machine until removal.
func (s *Service) Attach(tx *store.Tx, host id.Host) (id.Machine, error) {
	if host == "" {
		return "", problem.Invalid.Errorf("a Host is required")
	}
	m := id.New[id.Machine]()
	r, err := tx.Exec(`INSERT INTO machines(id,host) VALUES(?,?) ON CONFLICT(host) DO NOTHING`, m, host)
	if err != nil {
		return "", err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return "", problem.Conflict.Errorf("the Host is already attached")
	}
	return m, s.log.Touch(tx, events.Machine, string(m))
}

func (s *Service) Host(tx *store.Tx, m id.Machine) (id.Host, error) {
	var h id.Host
	err := tx.QueryRow(`SELECT host FROM machines WHERE id=?`, m).Scan(&h)
	if errors.Is(err, sql.ErrNoRows) {
		return "", problem.NotFound.Errorf("no such Machine")
	}
	return h, err
}

// Remove and Acquire serialize through the writer. Attached Machines have
// no external cleanup, so removal begins and ends in this transaction.
func (s *Service) Remove(tx *store.Tx, m id.Machine) error {
	s.mu.Lock()
	busy := s.leases[m] > 0
	s.mu.Unlock()
	if busy {
		return problem.Conflict.Errorf("Machine in use")
	}
	r, err := tx.Exec(`DELETE FROM machines WHERE id=? AND command_holds=0`, m)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		if _, err := s.Host(tx, m); errors.Is(err, problem.NotFound) {
			return nil
		} else if err != nil {
			return err
		}
		return problem.Conflict.Errorf("Machine has running commands")
	}
	return s.log.Touch(tx, events.Machine, string(m))
}

type Lease struct {
	Machine    link.Machine
	Release    func()
	id         id.Machine
	hosts      Hosts
	host       id.Host
	generation int64
}

// Ready checks the live binding, not merely connectivity. A reconnected
// Host can be online before its tools and network endpoints are installed.
func (l Lease) Ready() bool {
	_, ready := l.hosts.Ready(l.host)
	return ready && l.Machine.Info().Online
}

// Acquire pins the binding through Release, not just for the life of ctx.
func (s *Service) Acquire(ctx context.Context, m id.Machine) (Lease, error) {
	l := Lease{id: m, hosts: s.hosts}
	err := s.db.Write(ctx, func(tx *store.Tx) error {
		err := tx.QueryRow(`SELECT host,generation FROM machines WHERE id=?`, m).Scan(&l.host, &l.generation)
		if errors.Is(err, sql.ErrNoRows) {
			return problem.NotFound.Errorf("no such Machine")
		}
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.leases[m]++
		s.mu.Unlock()
		l.Release = sync.OnceFunc(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.leases[m]--
			if s.leases[m] == 0 {
				delete(s.leases, m)
			}
		})
		return nil
	})
	if err == nil {
		l.Machine, err = s.hosts.Machine(l.host)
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

// AcquireReady also allows time for a Host to reconnect after restart.
func (s *Service) AcquireReady(ctx context.Context, m id.Machine) (Lease, error) {
	for {
		l, err := s.Acquire(ctx, m)
		if !errors.Is(err, link.ErrOffline) {
			return l, err
		}
		select {
		case <-ctx.Done():
			return Lease{}, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// HoldCommand checks the binding again and records the hold in the same
// transaction that creates the command. The caller still releases the Lease.
func (l Lease) HoldCommand(tx *store.Tx) error {
	r, err := tx.Exec(`UPDATE machines SET command_holds=command_holds+1 WHERE id=? AND generation=?`, l.id, l.generation)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return problem.Conflict.Errorf("the Machine changed")
	}
	return nil
}

// ReleaseCommand runs only in the transaction recording a terminal result.
func (s *Service) ReleaseCommand(tx *store.Tx, m id.Machine) error {
	r, err := tx.Exec(`UPDATE machines SET command_holds=command_holds-1 WHERE id=?`, m)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return errors.New("missing Machine for active command")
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
