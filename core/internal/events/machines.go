package events

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
)

// SetOutage records a provisioning failure or a change in availability.
// A setup script failure has its own notice. An empty reason means ready;
// first readiness (without an open outage) is not a recovery.
func (l *Log) SetOutage(tx *store.Tx, project id.Project, member id.Member, reason string) error {
	if project == "" || member == "" {
		return errors.New("an outage needs a project and a member")
	}
	if reason == "setup" {
		return nil
	}
	query := `DELETE FROM outages WHERE project=? AND member=?`
	if reason != "" {
		query = `INSERT INTO outages(project,member) VALUES(?,?) ON CONFLICT DO NOTHING`
	}
	result, err := tx.Exec(query, project, member)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return err
	}
	e := Event{Project: project, Member: member, Type: MachineRecovered}
	if reason != "" {
		e.Type = MachineUnavailable
		e.Data, err = json.Marshal(map[string]string{"reason": reason})
		if err != nil {
			return err
		}
	}
	return l.Record(tx, e)
}

// MachineSample is local status of one provisioned primary binding. Existing
// Hosts should stay online; a managed Machine is allowed to sleep.
type MachineSample struct {
	Project                       id.Project
	Member                        id.Member
	Machine                       id.Machine
	Existing, Ready, PowerProblem bool
	Problem                       string
}

type binding struct {
	project id.Project
	member  id.Member
	machine id.Machine
}

// ObserveMachines samples and records in one transaction so a stale sample
// cannot outlive an assignment. The callback must use local state only: no
// acquisition, network calls or nested database access.
func (l *Log) ObserveMachines(ctx context.Context, db *store.DB, sample func(*store.Tx) ([]MachineSample, error)) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var previous map[binding]bool
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			next := map[binding]bool{}
			err := db.Write(ctx, func(tx *store.Tx) error {
				all, err := sample(tx)
				if err != nil {
					return err
				}
				for _, s := range all {
					key := binding{s.Project, s.Member, s.Machine}
					reason := s.Problem
					switch {
					case s.PowerProblem:
						reason = "power"
					case reason != "":
					case s.Existing && !s.Ready:
						reason = "offline"
					case !s.Ready:
						continue // Managed sleep neither opens nor resolves an outage.
					}
					if reason != "" {
						next[key] = true
						if !previous[key] {
							continue
						}
					}
					if err := l.SetOutage(tx, s.Project, s.Member, reason); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				if ctx.Err() == nil {
					slog.Warn("could not sample Machine availability")
				}
				previous = nil
				continue
			}
			previous = next
		}
	}
}
