package hosts

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/transport"
)

// RefreshRoute is called after a wake or a replacement, with an address from
// the place, never from the Host. Neither that address nor an installer
// registration proves ownership: the current pin must answer at the new URL.
func (s *Service) RefreshRoute(ctx context.Context, h id.Host, endpoint string) error {
	return s.refreshRoute(ctx, h, nil, endpoint)
}

func (s *Service) refreshRoute(ctx context.Context, h id.Host, expected link.PublicKey, endpoint string) error {
	if endpoint == "" || !validEndpoint(endpoint) {
		return problem.Invalid.Errorf("invalid Host route")
	}
	r := registration{host: h}
	var key link.PublicKey
	err := s.db.Read(ctx, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT public_key, endpoint, epoch FROM hosts WHERE id=? AND owner=? AND installing IS NULL`, h, s.key.Peer().ID).Scan(&key, &r.endpoint, &r.epoch)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return problem.Conflict
	}
	if err != nil {
		return err
	}
	r.peer, err = identity.PeerFromKey(key)
	if err != nil || id.Host(r.peer.MachineID()) != h || expected != nil && !bytes.Equal(key, expected) {
		return problem.Conflict
	}
	binding := s.binding(h)
	if binding == nil || binding.epoch != r.epoch || binding.dials == nil {
		return problem.Conflict
	}
	d := binding.dials
	if endpoint == r.endpoint {
		// Restored command holds also renew power without a foreground waiter.
		d.demand()
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Pause ordinary dials on the previous route while checking this one.
	// On success sync retires the old dialer before we release it.
	if err := d.acquire(ctx, nil); err != nil {
		return err
	}
	defer d.release()
	if s.binding(h) != binding {
		return problem.Conflict
	}
	conn, err := d.open(ctx, endpoint, true)
	for err != nil && ctx.Err() == nil {
		conn, err = d.open(ctx, endpoint, true)
	}
	if err != nil {
		return err
	}
	session, err := transport.Client(ctx, conn, s.scope(r), r.peer.MachineID())
	if err == nil {
		session.Close()
	} else {
		// The protocol is checked *after* the TLS pin. Let the ordinary
		// connection report an old protocol so Core can upgrade the Host.
		var old *transport.UnsupportedProtocol
		if !errors.As(err, &old) {
			return err
		}
	}
	err = s.db.Write(ctx, func(tx *store.Tx) error {
		// A concurrent revoke or route change invalidates this handshake.
		var current bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM hosts WHERE id=? AND epoch=?)`, h, r.epoch).Scan(&current); err != nil {
			return err
		}
		if !current {
			return problem.Conflict
		}
		return s.replaceRoute(tx, h, key, endpoint)
	})
	if err != nil {
		return err
	}
	return s.sync()
}
