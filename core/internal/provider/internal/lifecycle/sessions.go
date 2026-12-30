package lifecycle

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
	"github.com/acentricai/projects/core/internal/provider/internal/turn"
)

// Sessions uses the profile lock and the manager's admission mutex. Preference
// writes never rewrite a live native checkpoint (which has its own writer).
type Sessions struct {
	m            *Manager
	p            provider.Provider
	dir, account string
	validate     func(provider.Request) error
	native       func(string) (provider.SessionStatus, error)
}

func NewSessions(m *Manager, p provider.Provider, dir, account string, validate func(provider.Request) error, native func(string) (provider.SessionStatus, error)) *Sessions {
	s := &Sessions{m: m, p: p, dir: dir, account: account, validate: validate, native: native}
	m.sessions = s
	return s
}

type savedConfig struct {
	Account string
	Config  provider.SessionConfig
}

func (s *Sessions) path(id string) string {
	return filepath.Join(s.dir, fmt.Sprintf("config-%x.json", sha256.Sum256([]byte(id))))
}

func (s *Sessions) request(c provider.SessionConfig) provider.Request {
	return provider.Request{SessionID: c.ID, AccountID: s.account, Model: c.Model, Instructions: c.Instructions, Tools: c.Tools, Settings: c.Settings, Compaction: c.Compaction, ConfigRevision: c.Revision}
}

func (s *Sessions) check(c provider.SessionConfig) error {
	if !validID(c.ID) || !validID(c.Model) || !utf8.ValidString(c.Instructions) || c.Revision == 0 {
		return provider.ErrInvalidRequest
	}
	if _, err := turn.ValidateTools(c.Tools); err != nil {
		return err
	}
	if c.Settings.Reasoning == provider.ReasoningDefault || c.Settings.Verbosity == provider.VerbosityDefault {
		return provider.ErrInvalidRequest
	}
	if err := c.Settings.Validate(); err != nil {
		return err
	}
	return s.validate(s.request(c))
}

func (s *Sessions) read(id string) (provider.SessionConfig, error) {
	path := s.path(id)
	var saved savedConfig
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return saved.Config, provider.ErrSessionNotFound
	}
	if err != nil {
		return saved.Config, err
	}
	if checkpoint.DecodeStrict(path, data, &saved) != nil || saved.Account != s.account || saved.Config.ID != id || s.check(saved.Config) != nil {
		return provider.SessionConfig{}, provider.ErrSessionLost
	}
	return saved.Config, nil
}

// Check the selected revision again at admission. A concurrent edit between
// planning and Begin invalidates the snapshot instead of dispatching stale work.
func (s *Sessions) admit(r provider.Request) error {
	// Native recovery operates on the saved position.
	if r.Model == "" {
		return nil
	}
	c, err := s.read(r.SessionID)
	if errors.Is(err, provider.ErrSessionNotFound) && r.ConfigRevision == 0 && r.Settings == (provider.Settings{}) {
		return nil
	}
	if err != nil {
		return err
	}
	r.Layout = nil
	r.Input, r.RunID, r.Handoff, r.Images = "", "", nil, nil
	if !reflect.DeepEqual(s.request(c), r) {
		return provider.ErrConfigChanged
	}
	return nil
}

func (s *Sessions) available(ctx context.Context, id string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if s.m.closing {
		return provider.ErrClosed
	}
	if !validID(id) {
		return provider.ErrInvalidRequest
	}
	return nil
}

// Saving or restoring the baseline never requires a successful metadata
// request. Dispatch still verifies the actual native selection.
func (s *Sessions) checkOverrides(ctx context.Context, c provider.SessionConfig) error {
	x := c.Settings
	if x.Reasoning == "" && !x.Persistent && x.Speed != provider.SpeedFast && x.Verbosity == "" {
		return nil
	}
	if sub, ok := s.p.(provider.Subscription); ok {
		return sub.ValidateSettings(ctx, c.Model, x)
	}
	return nil
}

func (s *Sessions) CreateSession(ctx context.Context, c provider.SessionConfig) (provider.Session, error) {
	if c.Revision != 0 {
		return nil, provider.ErrInvalidRequest
	}
	c.Revision = 1
	if c.Settings.Reasoning == provider.ReasoningDefault {
		c.Settings.Reasoning = ""
	}
	if c.Settings.Verbosity == provider.VerbosityDefault {
		c.Settings.Verbosity = ""
	}

	s.m.mu.Lock()
	err := s.canCreate(ctx, c.ID)
	s.m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if err := s.check(c); err != nil {
		return nil, err
	}
	if err := s.checkOverrides(ctx, c); err != nil {
		return nil, err
	}
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	// A concurrent creator or a direct run could have claimed this ID
	// while the account check was in flight.
	if err := s.canCreate(ctx, c.ID); err != nil {
		return nil, err
	}
	if err := s.save(ctx, c); err != nil {
		return nil, err
	}
	return &handle{s, c.ID}, nil
}

// Caller holds the admission lock.
func (s *Sessions) canCreate(ctx context.Context, id string) error {
	if err := s.available(ctx, id); err != nil {
		return err
	}
	if s.m.active[id] != nil {
		return provider.ErrSessionBusy
	}
	if _, err := s.read(id); !errors.Is(err, provider.ErrSessionNotFound) {
		if err != nil {
			return err
		}
		return provider.ErrSessionExists
	}
	if _, err := s.native(id); !errors.Is(err, provider.ErrSessionNotFound) {
		if err != nil {
			return err
		}
		return provider.ErrSessionExists
	}
	return nil
}

func (s *Sessions) save(ctx context.Context, c provider.SessionConfig) error {
	if err := s.check(c); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return checkpoint.Write(s.path(c.ID), savedConfig{Account: s.account, Config: c})
}

func (s *Sessions) OpenSession(ctx context.Context, id string) (provider.Session, error) {
	h := &handle{s, id}
	if _, err := h.Config(ctx); err != nil {
		return nil, err
	}
	return h, nil
}

type handle struct {
	s  *Sessions
	id string
}

func (h *handle) Config(ctx context.Context) (provider.SessionConfig, error) {
	h.s.m.mu.Lock()
	defer h.s.m.mu.Unlock()
	if err := h.s.available(ctx, h.id); err != nil {
		return provider.SessionConfig{}, err
	}
	return h.s.read(h.id)
}

func (h *handle) edit(ctx context.Context, duringRun bool, apply func(*provider.SessionConfig) error) error {
	s := h.s
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	var validated uint64
	for {
		if err := s.available(ctx, h.id); err != nil {
			return err
		}
		op := s.m.active[h.id]
		if op != nil && (!duringRun || op.bridge == nil || op.ctx.Err() != nil) {
			return provider.ErrSessionBusy
		}
		status, err := s.native(h.id)
		if err != nil && !errors.Is(err, provider.ErrSessionNotFound) {
			return err
		}
		if status.State == provider.SessionRecoveryRequired && (op == nil || status.Interrupted == nil || status.Interrupted.RunID != op.bridge.RunID()) {
			return provider.ErrSessionLost
		}
		c, err := s.read(h.id)
		if err != nil {
			return err
		}
		previous := c
		if err := apply(&c); err != nil {
			return err
		}
		if reflect.DeepEqual(c, previous) {
			return nil
		}
		if c.Settings != previous.Settings && validated != previous.Revision {
			if err := s.check(c); err != nil {
				return err
			}
			// Native probes may wait for a worker. Drop the admission lock and
			// reapply the patch if another handle saved a revision in the meantime.
			s.m.mu.Unlock()
			err = s.checkOverrides(ctx, c)
			s.m.mu.Lock()
			if err != nil {
				return err
			}
			validated = previous.Revision
			continue
		}
		c.Revision++
		return s.save(ctx, c)
	}
}

func (h *handle) UpdateSettings(ctx context.Context, p provider.SettingsPatch) error {
	return h.edit(ctx, true, func(c *provider.SessionConfig) error {
		x := &c.Settings
		if p.Reasoning != "" {
			if p.Persistent != nil && *p.Persistent {
				return provider.ErrInvalidRequest
			}
			x.Reasoning = p.Reasoning
			x.Persistent = false
			if x.Reasoning == provider.ReasoningDefault {
				x.Reasoning = ""
			}
		}
		if p.Persistent != nil {
			x.Persistent = *p.Persistent
			if x.Persistent {
				x.Reasoning = ""
			}
		}
		if p.Speed != "" {
			x.Speed = p.Speed
		}
		if p.Verbosity != "" {
			x.Verbosity = p.Verbosity
			if x.Verbosity == provider.VerbosityDefault {
				x.Verbosity = ""
			}
		}
		return nil
	})
}

func (h *handle) UpdateInstructions(ctx context.Context, text string) error {
	return h.edit(ctx, false, func(c *provider.SessionConfig) error { c.Instructions = text; return nil })
}

func (h *handle) UpdateCompaction(ctx context.Context, v provider.CompactionSettings) error {
	return h.edit(ctx, false, func(c *provider.SessionConfig) error { c.Compaction = v; return nil })
}
