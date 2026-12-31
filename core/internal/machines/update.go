package machines

import (
	"context"
	"errors"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

var errUpdating = errors.New("waiting for a Host update")

func (s *Service) needsUpdate(h id.Host) bool {
	st := s.hostStatus(h)
	return st.Problem == hosts.Outdated || st.Ready && hosts.Newer(s.bundled, st.Version)
}

// Release the provisional wake lease before waiting. Nothing has been
// dispatched. On success the caller starts again at the binding check.
func (s *Service) awaitUpdate(ctx context.Context, m id.Machine) error {
	s.signal()
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	for {
		changed := s.log.Next()
		r, err := s.read(ctx, m)
		if err != nil {
			return err
		}
		if !r.updating {
			if s.hostStatus(r.Host).Problem != hosts.Outdated {
				return nil
			}
			if !hosts.Newer(s.bundled, r.Version) || r.updateTarget == s.bundled && (r.updateAttempts >= maxUpdates || r.updateAfter > time.Now().UnixMilli()) {
				return problem.Unavailable.Errorf("The sandbox needs a Host update before it can connect")
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.life.Done():
			return s.life.Err()
		case <-changed:
		}
	}
}

// The scanner runs at most one update per Machine. The database gate also
// fences new leases, restarts and deletion across a crash of Core. Never
// acquire a power lease here: only user work is allowed to wake Boat.
func (s *Service) update(m id.Machine) {
	ctx, cancel := context.WithTimeout(s.life, 4*time.Minute)
	defer cancel()
	var r record
	err := s.db.Write(ctx, func(tx *store.Tx) error {
		var err error
		r, err = load(tx, m)
		if err != nil {
			return err
		}
		if r.updating {
			return nil
		}
		if r.token == "" || r.State != Attached && r.State != SettingUp || !hosts.Newer(s.bundled, r.Version) || (!s.needsUpdate(r.Host) && r.updateIssue != "installation") {
			return problem.Conflict
		}
		if r.updateTarget != s.bundled {
			r.updateAttempts = 0
		} else if r.updateAttempts >= maxUpdates || r.updateAfter > time.Now().UnixMilli() {
			return problem.Busy
		}
		// The Host's command supervisors and journal survive an installation.
		// With an incompatible protocol they cannot finish reporting results
		// until the update. Temporary leases must always drain first.
		s.mu.RLock()
		held := s.leases[m]
		s.mu.RUnlock()
		if held != r.holds || r.holds > 0 && s.hostStatus(r.Host).Problem != hosts.Outdated {
			return problem.Busy
		}
		r.updateTarget = s.bundled
		_, err = tx.Exec(`UPDATE machines SET updating=1,update_target=?,update_attempts=?,update_after=0 WHERE id=?`, r.updateTarget, r.updateAttempts, m)
		if err != nil {
			return err
		}
		return s.log.Touch(tx, events.Machine, string(m))
	})
	if err != nil {
		return
	}
	fault.Point("machines/update/claimed")
	if s.life.Err() != nil {
		return
	}
	issue := s.replaceHost(ctx, r)
	if s.life.Err() != nil {
		return
	}
	fault.Point("machines/update/installed")
	var after int64
	switch issue {
	case "":
		r.Version, r.updateAttempts = r.updateTarget, 0
	case "skip":
		issue = r.updateIssue
		after = time.Now().Add(30 * time.Second).UnixMilli()
	default:
		r.updateAttempts++
		after = time.Now().Add(time.Minute << (r.updateAttempts - 1)).UnixMilli()
	}
	_ = s.db.Write(s.life, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE machines SET version=?,updating=0,update_attempts=?,update_after=?,update_issue=? WHERE id=?`, r.Version, r.updateAttempts, after, issue, m)
		if err != nil {
			return err
		}
		return s.log.Touch(tx, events.Machine, string(m))
	})
}

func (s *Service) replaceHost(ctx context.Context, r record) string {
	st := s.hostStatus(r.Host)
	if s.bundled != r.updateTarget || hosts.Newer(st.Version, r.updateTarget) || (st.Online && !hosts.ValidVersion(st.Version)) {
		return "skip"
	}
	if st.Problem != hosts.Outdated && st.Online {
		// A detached PTY holds no lease, but still belongs to the owner.
		machine, err := s.hosts.Machine(r.Host)
		if err != nil {
			return machineFailure(r.ID, "Machine Host update failed", "inspect", err)
		}
		check, stop := context.WithTimeout(ctx, 5*time.Second)
		sessions, err := machine.ListTerminals(check)
		stop()
		if err != nil {
			return machineFailure(r.ID, "Machine Host update failed", "inspect", err)
		}
		if len(sessions) != 0 {
			return "skip"
		}
	} else if st.Problem != hosts.Outdated && r.updateIssue != "installation" {
		return "skip"
	}
	power, err := s.boat.Inspect(ctx, r.Environment, r.token)
	if err != nil {
		return machineFailure(r.ID, "Machine Host update failed", "power", err)
	}
	if power.State != "awake" {
		return "skip"
	}
	endpoint, run, err := s.boat.Installer(ctx, r.Environment, r.token)
	if err != nil {
		return machineFailure(r.ID, "Machine Host update failed", "channel", err)
	}
	// Mark the first operation that can stop the service. Only from here
	// may recovery repeat the installer with no Host connection. A crash
	// before the PTY check above must never bypass that check on startup.
	if err = s.db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE machines SET update_issue='installation' WHERE id=? AND updating`, r.ID)
		return err
	}); err != nil {
		return machineFailure(r.ID, "Machine Host update failed", "checkpoint", err)
	}
	// On a cold start only the Boat generation may change. InstallBound
	// verifies the pin at that route, probes the new running tools
	// and rolls back on failure. A retry recovers an interrupted journal.
	fault.Point("machines/update/before-install")
	spec := sandboxHost(r, endpoint, r.updateTarget)
	_, err = s.handlers.Installer.InstallBound(ctx, run, spec, func(reg hosts.Registration) error {
		if reg.ID != r.Host {
			return problem.Conflict
		}
		return ctx.Err()
	})
	if err != nil {
		return machineFailure(r.ID, "Machine Host update failed", "installation", err)
	}
	return ""
}
