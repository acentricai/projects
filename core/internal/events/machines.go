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
	Idle                          bool // Managed and offline without a hold or known fault.
	Problem                       string
	Updating                      bool
	UpdateReason                  string
	Restarting                    bool
	RestartIssue                  string
	RestartGeneration             int64 // Includes a restart completed entirely between two samples.
}

// A managed Machine sleeping, or a setup failure, does not count as a
// missed sample and cannot close an outage either.
func (s MachineSample) status() (reason string, observed bool) {
	switch {
	case s.PowerProblem:
		return "power", true
	case s.Problem == "setup":
		return "", false
	case s.Problem != "":
		return s.Problem, true
	case s.Existing && !s.Ready:
		return "offline", true
	default:
		return "", s.Ready
	}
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
	var previous map[binding]MachineSample
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		next := map[binding]MachineSample{}
		err := db.Write(ctx, func(tx *store.Tx) error {
			all, err := sample(tx)
			if err != nil {
				return err
			}
			for _, s := range all {
				key := binding{s.Project, s.Member, s.Machine}
				next[key] = s
				prior, seen := previous[key]
				if !seen || prior != s {
					if err := l.TouchMember(tx, s.Project, s.Member); err != nil {
						return err
					}
				}
				reason, observed := s.status()
				if !observed {
					continue
				}
				if reason != "" {
					if old, _ := prior.status(); !seen || old == "" {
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
