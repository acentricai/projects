package hosts

import (
	"context"
	"errors"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link/identity"
)

// RegisterInstall permits a retry only for the same pin. The
// installer must never revoke a pre-existing Host if verification fails.
func (s *Service) RegisterInstall(ctx context.Context, reg Registration) (created bool, err error) {
	if !(reg.Mode == "reverse-ws" && reg.Endpoint == "" || reg.Mode == "websocket" && reg.Endpoint != "") {
		return false, problem.Invalid.Errorf("invalid Host installation route")
	}
	peer, err := identity.PeerFromKey(reg.PublicKey)
	if err != nil {
		return false, problem.Invalid.Errorf("invalid Host key")
	}
	if id.Host(peer.MachineID()) != reg.ID {
		return false, problem.Conflict.Errorf("Host ID does not match the key")
	}
	var known bool
	err = s.db.Write(ctx, func(tx *store.Tx) error {
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM hosts WHERE id=?)`, reg.ID).Scan(&known); err != nil {
			return err
		}
		_, err := s.RegisterAt(tx, reg.PublicKey, reg.Endpoint)
		return err
	})
	if known && reg.Mode == "websocket" && errors.Is(err, problem.Conflict) {
		return false, s.refreshRoute(ctx, reg.ID, reg.PublicKey, reg.Endpoint)
	}
	if err != nil {
		return false, err
	}
	return !known, s.sync()
}

// Refresh asks for an immediate reconnect or a health check, not a reinstall.
func (s *Service) Refresh(host id.Host) error {
	b := s.binding(host)
	if b == nil {
		return problem.NotFound.Errorf("no such Host")
	}
	if b.dials != nil {
		b.dials.demand()
	}
	b.machine.Refresh()
	return nil
}
