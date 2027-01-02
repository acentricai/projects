package hosts

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/remote"
)

//go:embed schema
var files embed.FS
var Schema = store.Schema{Module: "hosts", Files: files}

type registration struct {
	host     id.Host
	peer     identity.Peer
	endpoint string // Empty for incoming connections. Outgoing URLs are private.
	epoch    string
	state    remote.State
}

func validEndpoint(address string) bool {
	if address == "" {
		return true
	}
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.Contains(address, "#") {
		return false
	}
	if port := u.Port(); port != "" || strings.HasSuffix(u.Host, ":") {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return false
		}
	}
	return u.Scheme == "wss" || (u.Scheme == "ws" && net.ParseIP(u.Hostname()).IsLoopback())
}

// Register enrolls a Host that dials Core. Installing again must not change
// either the registered key or the route.
func (s *Service) Register(tx *store.Tx, key link.PublicKey) (id.Host, error) {
	return s.RegisterAt(tx, key, "")
}

// RegisterAt is Register with a private dial target supplied by the place.
func (s *Service) RegisterAt(tx *store.Tx, key link.PublicKey, endpoint string) (id.Host, error) {
	p, err := identity.PeerFromKey(key)
	if err != nil || !validEndpoint(endpoint) {
		return "", problem.Invalid.Errorf("invalid Host key or WebSocket endpoint")
	}
	host := id.Host(p.MachineID())
	var saved id.Host
	var address string
	var previous []byte
	var installing bool
	err = tx.QueryRow(`SELECT id, public_key, endpoint, installing IS NOT NULL FROM hosts WHERE id=? OR public_key=?`, host, key).Scan(&saved, &previous, &address, &installing)
	if err == nil {
		if installing || saved != host || !bytes.Equal(key, previous) || address != endpoint {
			return "", problem.Conflict.Errorf("different Host pin or route")
		}
		return host, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	state, err := json.Marshal(remote.State{Info: link.Info{ID: p.MachineID()}})
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(`INSERT INTO hosts(id,public_key,owner,endpoint,epoch,state) VALUES(?,?,?,?,?,?)`, host, key, s.key.Peer().ID, endpoint, rand.Text(), state)
	if err != nil {
		return "", err
	}
	tx.AfterCommit(s.wake)
	return host, nil
}

// replaceRoute retires the old binding, invalidating outstanding sessions.
func (s *Service) replaceRoute(tx *store.Tx, host id.Host, key link.PublicKey, endpoint string) error {
	peer, err := identity.PeerFromKey(key)
	if err != nil || !validEndpoint(endpoint) {
		return problem.Invalid.Errorf("invalid Host key or WebSocket endpoint")
	}
	if id.Host(peer.MachineID()) != host {
		return problem.Conflict.Errorf("Host key mismatch")
	}
	var previous string
	if err := tx.QueryRow(`SELECT endpoint FROM hosts WHERE id=? AND public_key=? AND installing IS NULL`, host, key).Scan(&previous); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return problem.NotFound.Errorf("unknown Host pin")
		}
		return err
	}
	if previous == endpoint {
		return nil
	}
	_, err = tx.Exec(`UPDATE hosts SET endpoint=?,epoch=? WHERE id=?`, endpoint, rand.Text(), host)
	if err == nil {
		tx.AfterCommit(s.wake)
	}
	return err
}

func (s *Service) records(ctx context.Context) (map[id.Host]registration, error) {
	records := map[id.Host]registration{}
	err := s.db.Read(ctx, func(tx *store.Tx) error {
		rows, err := tx.Query(`SELECT id,public_key,owner,endpoint,epoch,state FROM hosts`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r registration
			var key, data []byte
			var owner identity.PeerID
			if err := rows.Scan(&r.host, &key, &owner, &r.endpoint, &r.epoch, &data); err != nil {
				return err
			}
			peer, err := identity.PeerFromKey(key)
			if err != nil || id.Host(peer.MachineID()) != r.host || owner != s.key.Peer().ID {
				return fmt.Errorf("missing or changed Host pin or Core identity for %s", r.host)
			}
			if !validEndpoint(r.endpoint) || r.epoch == "" || json.Unmarshal(data, &r.state) != nil || r.state.Info.ID != peer.MachineID() {
				return fmt.Errorf("invalid registration for %s", r.host)
			}
			r.peer = peer
			records[r.host] = r
		}
		return rows.Err()
	})
	return records, err
}

// Pin checks run on every stream and on a timer, even if the wake after
// a revoke or a route replacement has not yet been processed.
func (s *Service) scope(r registration) *identity.Identity {
	return s.key.WithMachinePin(func(ctx context.Context) (identity.TrustedMachine, error) {
		err := s.db.Read(ctx, func(tx *store.Tx) error {
			var ok bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM hosts WHERE id=? AND epoch=? AND public_key=? AND owner=?)`, r.host, r.epoch, r.peer.PublicKey, s.key.Peer().ID).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return link.ErrDenied
			}
			return nil
		})
		return identity.TrustedMachine{ID: link.MachineID(r.host), TrustedPeer: identity.TrustedPeer{Peer: r.peer}}, err
	})
}

func (s *Service) persist(r registration) func(context.Context, remote.State) error {
	return func(ctx context.Context, state remote.State) error {
		data, err := json.Marshal(state)
		if err != nil {
			return err
		}
		return s.db.Write(ctx, func(tx *store.Tx) error {
			result, err := tx.Exec(`UPDATE hosts SET state=? WHERE id=? AND epoch=?`, data, r.host, r.epoch)
			if err != nil {
				return err
			}
			count, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if count == 0 {
				return link.ErrOffline
			}
			return nil
		})
	}
}

// Enroll is the keyed operator operation. An installation retry may refresh
// an existing Host, but a second independent enrollment must not reuse a key.
func (s *Service) Enroll(ctx context.Context, request store.Request, host id.Host, key link.PublicKey, endpoint string) error {
	err := s.db.Write(ctx, func(tx *store.Tx) error {
		_, replay, err := store.Replay(tx, request)
		if err != nil {
			return err
		}
		var enrolled bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM hosts WHERE public_key=?)`, key).Scan(&enrolled); err != nil {
			return err
		}
		if replay {
			if !enrolled {
				return problem.NotFound.Errorf("Host has been revoked")
			}
			return nil
		}
		if enrolled {
			return problem.Conflict.Errorf("Host key is already in use")
		}
		registered, err := s.RegisterAt(tx, key, endpoint)
		if err != nil {
			return err
		}
		if registered != host {
			return problem.Conflict.Errorf("Host ID does not match the key")
		}
		return store.Save(tx, request, string(host))
	})
	if err != nil {
		return err
	}
	return s.sync()
}
