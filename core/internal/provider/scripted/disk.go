package scripted

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

// OpenDisk is the restartable variant for core-dev. An open profile belongs to
// one runtime at a time, just as it does with a native adapter.
func OpenDisk(profile provider.Profile, play func(*Turn)) (*Provider, error) {
	if err := profile.Validate(); err != nil {
		return nil, err
	}
	p := New(play)
	p.home, p.account = profile.Home, profile.AccountID
	return p, nil
}

// Keep one checkpoint per session. In-flight model output is not a commit:
// after a stop it may be rolled back, never continued or adopted. Only an
// explicit completed report (Turn.Lose) supplies evidence for adoption.
type snapshot struct {
	Account string
	Config  provider.SessionConfig
	Status  provider.SessionStatus
	Report  provider.RecoveryReport
	Known   []string         // See session.known.
	Events  []provider.Event // The wire representation of Report.Items.
}

func (p *Provider) path(id string) string {
	return filepath.Join(p.home, fmt.Sprintf("session-%x.json", sha256.Sum256([]byte(id))))
}

func (p *Provider) find(id string) (*session, error) {
	if s := p.sessions[id]; s != nil {
		return s, nil
	}
	if p.home == "" {
		return nil, provider.ErrSessionNotFound
	}
	data, err := os.ReadFile(p.path(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, provider.ErrSessionNotFound
	}
	if err != nil {
		return nil, err
	}
	var x snapshot
	if err := json.Unmarshal(data, &x); err != nil {
		return nil, err
	}
	if x.Account != p.account || x.Config.ID != id || x.Status.SessionID != id {
		return nil, provider.ErrProtocol
	}
	for _, e := range x.Events {
		x.Report.Items = append(x.Report.Items, e.Item)
	}
	s := &session{p: p, config: x.Config, status: x.Status, report: x.Report, known: x.Known}
	p.sessions[id] = s
	return s, nil
}

// save publishes a complete replacement. An interrupted write leaves the
// previous checkpoint in place. The caller holds the session lock.
func (s *session) save() (err error) {
	if s.writeErr != nil {
		return s.writeErr
	}
	defer func() { s.writeErr = err }()
	if s.p.home == "" {
		return nil
	}
	x := snapshot{Account: s.p.account, Config: s.config, Status: s.status, Report: s.report, Known: s.known}
	if x.Status.State == provider.SessionRunning {
		x.Status.State = provider.SessionRecoveryRequired
		x.Status.Interrupted = s.active
		x.Status.RunRef, x.Status.RunID, x.Status.StartedAt = nil, "", time.Time{}
		x.Report = provider.RecoveryReport{Ended: true, NativeState: provider.NativeRunInterrupted, RunID: s.active.RunID, CanRollback: true, ItemsPartial: true}
	}
	for i, item := range x.Report.Items {
		x.Events = append(x.Events, provider.Event{RunID: x.Report.RunID, Sequence: uint64(i), Item: item})
	}
	x.Report.Items = nil
	f, err := os.CreateTemp(s.p.home, ".saving-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(x)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), s.p.path(x.Config.ID)); err != nil {
		return err
	}
	dir, err := os.Open(s.p.home)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
