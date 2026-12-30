package network

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"strings"
	"sync"

	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

//go:embed schema
var files embed.FS
var Schema = store.Schema{Module: "network", Files: files}

type Service struct {
	db       *store.DB
	machines *machines.Service
	jobs     *commands.Service
	mu       sync.Mutex
	active   map[int64]*group // exposure generation -> callers and cooldown
}

func New(db *store.DB, ms *machines.Service, jobs *commands.Service) *Service {
	return &Service{db: db, machines: ms, jobs: jobs, active: make(map[int64]*group)}
}

// Release runs in the transaction returning an idle Machine to the owner.
// Machine leases exclude active connections. Deleting a Machine cascades.
func Release(tx *store.Tx, m id.Machine) error {
	_, err := tx.Exec(`DELETE FROM exposures WHERE machine=?`, m)
	return err
}

func (s *Service) Allowed(ctx context.Context, h id.Host) bool {
	return s.db.Read(ctx, func(tx *store.Tx) error { _, _, err := s.machines.NetworkSource(tx, h); return err }) == nil
}

type Port struct {
	Number uint16 `json:"port"`
	Ensure string `json:"ensure,omitempty"`
}

type Listing struct {
	Hostname string `json:"hostname"`
	Ports    []Port `json:"ports"`
}

func (s *Service) List(ctx context.Context, h id.Host) (Listing, error) {
	out := Listing{Ports: []Port{}}
	err := s.db.Read(ctx, func(tx *store.Tx) error {
		m, n, err := s.machines.NetworkSource(tx, h)
		if err != nil {
			return err
		}
		out.Hostname = n.Hostname
		rows, err := tx.Query(`SELECT port,ensure FROM exposures WHERE machine=? ORDER BY port`, m)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p Port
			if err := rows.Scan(&p.Number, &p.Ensure); err != nil {
				return err
			}
			out.Ports = append(out.Ports, p)
		}
		return rows.Err()
	})
	return out, err
}

func ValidEnsure(path string) bool {
	return strings.HasPrefix(path, "/") && len(path) <= 4096 && !strings.ContainsAny(path, "\r\n\x00")
}

func (s *Service) Expose(ctx context.Context, h id.Host, p Port) (string, error) {
	if p.Ensure != "" && !ValidEnsure(p.Ensure) {
		return "", problem.Invalid
	}
	return s.change(ctx, h, p, true)
}

func (s *Service) Unexpose(ctx context.Context, h id.Host, port uint16) (string, error) {
	return s.change(ctx, h, Port{Number: port}, false)
}

func (s *Service) change(ctx context.Context, h id.Host, p Port, expose bool) (string, error) {
	if p.Number == 0 {
		return "", problem.Invalid
	}
	var hostname string
	var previous int64
	err := s.db.Write(ctx, func(tx *store.Tx) error {
		m, n, err := s.machines.NetworkSource(tx, h)
		if err != nil {
			return err
		}
		hostname = n.Hostname
		var old string
		err = tx.QueryRow(`SELECT generation,ensure FROM exposures WHERE machine=? AND port=?`, m, p.Number).Scan(&previous, &old)
		if err == nil {
			if expose && old == p.Ensure {
				previous = 0
				return nil
			}
			if _, err = tx.Exec(`DELETE FROM exposures WHERE generation=?`, previous); err != nil {
				return err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if expose {
			_, err := tx.Exec(`INSERT INTO exposures(machine,port,ensure) VALUES(?,?,?)`, m, p.Number, p.Ensure)
			return err
		}
		return nil
	})
	if err == nil && previous != 0 {
		s.retire(previous)
	}
	return hostname, err
}
