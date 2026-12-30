package hosts

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"time"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link/identity"
)

// A fresh install has a provisional pin so the Host can call back. Only
// verification of the running release and tools socket turns that pin into
// a permanent enrollment, in the same transaction that attaches the Machine.
// An update, by contrast, must not change any registration or assignment.
func (l *Links) Complete(ctx context.Context, token string, reg Registration, update bool, attach func(*store.Tx, id.Machine, id.Host) error) error {
	peer, err := identity.PeerFromKey(reg.PublicKey)
	if err != nil || reg.ID != id.Host(peer.MachineID()) || reg.Endpoint != "" || reg.Mode != "reverse-ws" || reg.Address != l.callback || l.callback == "" {
		return problem.Invalid.Errorf("invalid personal Host registration")
	}
	s := l.core
	digest := sha256.Sum256([]byte(token))
	var a Invitation
	var conflict bool
	err = s.db.Write(ctx, func(tx *store.Tx) error {
		var enrolled, matches bool
		err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM hosts WHERE id=?), EXISTS(SELECT 1 FROM hosts WHERE id=? AND public_key=? AND endpoint='' AND installing IS NULL)`, reg.ID, reg.ID, reg.PublicKey).Scan(&enrolled, &matches)
		if err != nil {
			return err
		}
		// The local installation may have been disconnected. Only that case
		// permits the installer to submit this link for a fresh enrollment.
		if update && !enrolled {
			return problem.NotFound.Errorf("Host is no longer enrolled")
		}
		err = tx.QueryRow(`DELETE FROM install_links WHERE digest=? AND expires>? RETURNING id,version`, digest[:], time.Now().UnixMilli()).Scan(&a.ID, &a.Version)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInvitation
		}
		if err != nil {
			return err
		}
		if update || enrolled {
			conflict = !update || !matches
			return nil
		}
		if _, err = s.Register(tx, reg.PublicKey); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE hosts SET installing=? WHERE id=?`, a.ID, reg.ID)
		return err
	})
	if err != nil {
		return err
	}
	if conflict {
		return problem.Conflict.Errorf("Host already enrolled or not a personal Host")
	}
	fault.Point("hosts/install/consumed")
	if !update {
		defer func() {
			if err != nil {
				l.rollback(reg.ID, a.ID)
			}
		}()
		if err = s.sync(); err != nil {
			return err
		}
	}
	if _, err = s.confirm(ctx, reg.ID, a.Version, 55*time.Second); err != nil {
		return problem.Unavailable.Errorf("Host did not confirm the requested release and tools connection")
	}
	if update {
		return nil
	}
	err = s.db.Write(ctx, func(tx *store.Tx) error {
		var h id.Host
		err := tx.QueryRow(`UPDATE hosts SET installing=NULL WHERE id=? AND installing=? RETURNING id`, reg.ID, a.ID).Scan(&h)
		if errors.Is(err, sql.ErrNoRows) {
			return problem.Conflict.Errorf("installation revoked")
		}
		if err != nil {
			return err
		}
		return attach(tx, a.ID, h)
	})
	return err
}

// A delayed cleanup must never delete a newer registration for the same key.
func (l *Links) rollback(h id.Host, m id.Machine) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = l.core.db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM hosts WHERE id=? AND installing=?`, h, m)
		tx.AfterCommit(l.core.wake)
		return err
	})
}

// Disconnect revokes access in the same transaction as the Machine's removal.
func (s *Service) Disconnect(tx *store.Tx, h id.Host) error {
	_, err := tx.Exec(`DELETE FROM hosts WHERE id=?`, h)
	if err == nil {
		tx.AfterCommit(s.wake)
	}
	return err
}
