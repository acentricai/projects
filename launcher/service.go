package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/acentricai/projects/internal/launcher"
	"github.com/acentricai/projects/internal/release"
)

type service struct {
	root    string
	grants  sync.Mutex
	mu      sync.Mutex
	state   launcher.State
	changed chan struct{}
	config  config
	wake    chan struct{}
}

// The intent survives a killed launcher, including a stop in progress.
type config struct {
	Settings launcher.Settings `json:"settings"`
	Listen   string            `json:"listen"`
	Want     launcher.Phase    `json:"want"`
}

func newService(root string) (*service, error) {
	link, err := os.Readlink(filepath.Join(root, "current"))
	if err != nil {
		return nil, err
	}
	version := filepath.Base(link)
	if !release.ValidVersion(version) || link != filepath.Join("versions", version) {
		return nil, errors.New("invalid installed version")
	}
	for _, dir := range []string{"logs", "core", "connection"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			return nil, err
		}
	}
	s := &service{root: root, changed: make(chan struct{}), wake: make(chan struct{}, 1)}
	data, err := os.ReadFile(filepath.Join(root, "settings.json"))
	if errors.Is(err, os.ErrNotExist) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		address := ln.Addr().String()
		ln.Close()
		if err := s.save(config{Settings: launcher.Settings{Channel: "stable"}, Listen: address, Want: launcher.Stopped}); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	} else if err = json.Unmarshal(data, &s.config); err != nil {
		return nil, err
	}
	phase := s.config.Want
	switch phase {
	case launcher.Running:
		phase = launcher.Starting
	case launcher.Stopped, launcher.Stopping:
	default:
		return nil, errors.New("invalid launcher settings")
	}
	s.state = launcher.State{Revision: time.Now().UnixMilli(), Version: version, Phase: phase, Settings: s.config.Settings}
	return s, nil
}

func writeJSON(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if err = os.WriteFile(path+".tmp", data, 0600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func (s *service) save(c config) error {
	if err := writeJSON(filepath.Join(s.root, "settings.json"), c); err != nil {
		return err
	}
	s.config = c
	return nil
}

// Published slices and pointers are immutable. Changes wake every waiter.
func (s *service) notify() {
	s.state.Revision++
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *service) State(ctx context.Context, revision int64) (launcher.State, error) {
	s.mu.Lock()
	if revision == s.state.Revision {
		changed := s.changed
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return launcher.State{}, ctx.Err()
		case <-changed:
		case <-time.After(30 * time.Second):
		}
		s.mu.Lock()
	}
	view := s.state
	s.mu.Unlock()
	if view.Address != "" {
		view.Working = s.working(ctx)
	}
	return view, nil
}

func conflict(text string) error { return &launcher.Error{Code: launcher.Conflict, Message: text} }
func invalid(text string) error  { return &launcher.Error{Code: launcher.Invalid, Message: text} }

func (s *service) Start(context.Context) error { return s.request(launcher.Running) }
func (s *service) Stop(context.Context) error  { return s.request(launcher.Stopping) }
func (s *service) request(want launcher.Phase) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Return || s.state.Phase == launcher.Updating {
		return conflict("Finish the update first.")
	}
	if s.state.Phase == launcher.Stopping && want == launcher.Running {
		return conflict("Projects is still stopping. Try again in a moment.")
	}
	if s.state.Phase != launcher.Failed && (want == s.config.Want || want == launcher.Stopping && s.state.Phase == launcher.Stopped) {
		return nil
	}
	c := s.config
	c.Want = want
	if err := s.save(c); err != nil {
		return err
	}
	s.state.Phase = launcher.Stopping
	if want == launcher.Running {
		s.state.Phase = launcher.Starting
	}
	s.state.Address, s.state.Problem = "", ""
	s.notify()
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return nil
}

func (s *service) Set(_ context.Context, v launcher.Settings) error {
	if v.Channel != "stable" && v.Channel != "nightly" {
		return invalid("Choose stable or nightly.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.config
	c.Settings = v
	if err := s.save(c); err != nil {
		return err
	}
	s.state.Settings = v
	s.notify()
	return nil
}

func (s *service) Open(ctx context.Context) (string, error) {
	s.mu.Lock()
	address := s.state.Address
	s.mu.Unlock()
	if address == "" {
		return "", conflict("Start Projects first.")
	}
	var pair struct{ Link string }
	if err := s.operator(ctx, "POST", "/v1/pairing-keys", &pair); err != nil || !strings.HasPrefix(pair.Link, address+"/pair#") {
		return "", &launcher.Error{Code: launcher.Unavailable, Message: "Couldn’t open Projects. Try again in a moment."}
	}
	return pair.Link, nil
}

func (s *service) Allow(ctx context.Context, c launcher.Core) error {
	if strings.TrimSpace(c.Name) == "" {
		return invalid("Give this computer a name.")
	}
	return s.access(ctx, "allow", c)
}
func (s *service) Deny(ctx context.Context, key ed25519.PublicKey) error {
	return s.access(ctx, "deny", launcher.Core{PublicKey: key})
}
func (s *service) access(ctx context.Context, op string, c launcher.Core) error {
	if len(c.PublicKey) != ed25519.PublicKeySize {
		return invalid("This isn’t a Core public key.")
	}
	// Serialize grants and their list snapshots, but never block State while
	// the connection ends commands for a revoked Core.
	s.grants.Lock()
	defer s.grants.Unlock()
	s.mu.Lock()
	running := s.state.Phase == launcher.Running
	s.mu.Unlock()
	if !running {
		return conflict("Start Projects first.")
	}
	if _, err := s.connection(ctx, op, c); err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	list, err := s.connection(ctx, "list", launcher.Core{})
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.Cores = list.Cores
	s.notify()
	return nil
}

func (s *service) Look(context.Context) error           { return conflict("No update channel is configured.") }
func (s *service) Update(context.Context, string) error { return conflict("No update is available.") }
func (s *service) Return(context.Context) error {
	return conflict("There is no failed update to return from.")
}
