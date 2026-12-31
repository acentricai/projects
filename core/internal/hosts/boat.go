package hosts

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/url"
	"strconv"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/transport"
)

// A cold start changes Boat's generation, not the sandbox, port or token.
// Compare the rest of the address, including any future query parameters.
func boatRoute(endpoint string) (string, string, bool) {
	u, err := url.Parse(endpoint)
	if err != nil || endpoint == "" || !validEndpoint(endpoint) {
		return "", "", false
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q["_generation"]) != 1 {
		return "", "", false
	}
	generation := q.Get("_generation")
	if _, err := strconv.ParseUint(generation, 10, 64); err != nil {
		return "", "", false
	}
	q.Del("_generation")
	u.RawQuery = q.Encode()
	return u.String(), generation, true
}

// RefreshBoat is called after a wake or a replacement, with an address from
// the provider, never from the Host. Neither that address nor an installer
// registration proves ownership: the current pin must answer at the new URL.
func (s *Service) RefreshBoat(ctx context.Context, h id.Host, endpoint string) error {
	return s.refreshBoat(ctx, h, nil, endpoint)
}

func (s *Service) refreshBoat(ctx context.Context, h id.Host, expected link.PublicKey, endpoint string) error {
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
	if endpoint == r.endpoint {
		// Restored command holds also renew power without a foreground waiter.
		if b := s.binding(h); b != nil && b.epoch == r.epoch && b.dials != nil {
			b.dials.demand()
		}
		return nil
	}
	a, _, ok := boatRoute(r.endpoint)
	b, generation, valid := boatRoute(endpoint)
	if !ok || !valid || a != b {
		return problem.Conflict
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Pause ordinary dials on the previous generation while checking this
	// one. On success sync retires the old dialer before we release it.
	binding := s.binding(h)
	if binding == nil || binding.epoch != r.epoch || binding.dials == nil {
		return problem.Conflict
	}
	d := binding.dials
	if err := d.acquire(ctx, nil); err != nil {
		return err
	}
	defer d.release()
	if s.binding(h) != binding {
		return problem.Conflict
	}
	conn, err := d.open(ctx, endpoint, generation)
	for err != nil && ctx.Err() == nil {
		conn, err = d.open(ctx, endpoint, generation)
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
		return s.ReplaceRoute(tx, h, key, endpoint)
	})
	if err != nil {
		return err
	}
	return s.sync()
}
