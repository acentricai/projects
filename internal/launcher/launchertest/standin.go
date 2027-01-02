package launchertest

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"slices"
	"sync"
	"time"

	"github.com/acentricai/projects/internal/launcher"
	"github.com/acentricai/projects/internal/release"
)

// StandIn is a launcher that starts nothing. Use New.
type StandIn struct {
	mu        sync.Mutex
	state     launcher.State
	changed   chan struct{} // Closed by the next change.
	key       ed25519.PublicKey
	published map[string]map[string]Kind // By channel and version.
	previous  string
	tasks     []*bool
}

func New() *StandIn {
	key, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		panic(err)
	}
	return &StandIn{key: key, changed: make(chan struct{}), published: map[string]map[string]Kind{"stable": {}, "nightly": {}}, state: launcher.State{
		Revision: 1, Version: "v1.0.0", Phase: launcher.Stopped, Cores: []launcher.Core{}, Settings: launcher.Settings{Channel: "stable"},
	}}
}

// Setup is for the tests that every launcher passes.
func (s *StandIn) Setup() Setup {
	return Setup{Service: s, Publish: s.Publish, Running: s.Running, Kill: s.Kill, Work: s.Work}
}

func (s *StandIn) Publish(channel, version string, kind Kind) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.published[channel][version] = kind
}

func (s *StandIn) Running() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Address == "" {
		return ""
	}
	return s.state.Version
}

// Kill changes nothing that anybody would notice, because Core is back at once.
func (s *StandIn) Kill() { _ = s.change(func() error { return nil }) }

func (s *StandIn) Work() func() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	task := new(bool)
	*task = true
	s.tasks = append(s.tasks, task)
	return func() bool { s.mu.Lock(); defer s.mu.Unlock(); return *task }
}

// Change lets a test show any state, such as half a download.
func (s *StandIn) Change(f func(*launcher.State)) {
	_ = s.change(func() error { f(&s.state); return nil })
}

func (s *StandIn) change(f func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := f(); err != nil {
		return err
	}
	s.state.Revision++
	close(s.changed)
	s.changed = make(chan struct{})
	return nil
}

func (s *StandIn) State(ctx context.Context, revision int64) (launcher.State, error) {
	s.mu.Lock()
	if changed := s.changed; revision == s.state.Revision {
		s.mu.Unlock()
		select {
		case <-changed:
		case <-time.After(30 * time.Second):
		case <-ctx.Done():
			return launcher.State{}, ctx.Err()
		}
		s.mu.Lock()
	}
	defer s.mu.Unlock()
	state := s.state
	state.Cores = slices.Clone(state.Cores)
	return state, nil
}

func conflict(text string) error { return &launcher.Error{Code: launcher.Conflict, Message: text} }

func (s *StandIn) run(version string) {
	s.state.Version, s.state.Phase, s.state.Problem, s.state.Return = version, launcher.Running, "", false
	s.state.Address, s.state.PublicKey, s.state.Update = "http://127.0.0.1:4310", s.key, nil
}

func (s *StandIn) end(phase launcher.Phase) {
	s.state.Phase, s.state.Address, s.state.Working = phase, "", 0
	for _, task := range s.tasks {
		*task = false
	}
}

func (s *StandIn) Start(context.Context) error {
	return s.change(func() error {
		if s.state.Phase == launcher.Failed {
			return conflict("The last update has to be undone first.")
		}
		s.run(s.state.Version)
		return nil
	})
}

func (s *StandIn) Stop(context.Context) error {
	return s.change(func() error { s.end(launcher.Stopped); return nil })
}

func (s *StandIn) Open(context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Address == "" {
		return "", conflict("Core doesn't run. Start it first.")
	}
	return s.state.Address + "/pair#" + rand.Text(), nil
}

func (s *StandIn) Look(context.Context) error {
	return s.change(func() error {
		newest := s.state.Version
		for version := range s.published[s.state.Settings.Channel] {
			if release.Newer(version, newest) {
				newest = version
			}
		}
		if newest == s.state.Version {
			s.state.Offer = nil
		} else if s.state.Offer == nil || s.state.Offer.Version != newest {
			kind := s.published[s.state.Settings.Channel][newest]
			s.state.Offer = &launcher.Offer{Version: newest, Size: 60 << 20, OneWay: kind == OneWay || kind == BrokenOneWay}
		}
		return nil
	})
}

func (s *StandIn) Update(_ context.Context, version string) error {
	return s.change(func() error {
		if s.state.Offer == nil || s.state.Offer.Version != version {
			return conflict("This version isn't offered any more. Look again.")
		}
		switch s.published[s.state.Settings.Channel][version] {
		case Refusing, Broken:
			s.state.Offer = &launcher.Offer{Version: version, Size: s.state.Offer.Size, Problem: "The new version didn't start, so the previous one goes on."}
		case BrokenOneWay:
			s.previous = s.state.Version
			s.end(launcher.Failed)
			s.state.Version, s.state.Offer, s.state.Return = version, nil, true
			s.state.Problem = "The new version didn't start, but it has already changed the data."
		default:
			s.state.Offer = nil
			s.run(version)
		}
		return nil
	})
}

func (s *StandIn) Return(context.Context) error {
	return s.change(func() error {
		if !s.state.Return {
			return conflict("There is no failed update to return from.")
		}
		s.run(s.previous)
		return nil
	})
}

func (s *StandIn) Set(_ context.Context, settings launcher.Settings) error {
	return s.change(func() error {
		if _, ok := s.published[settings.Channel]; !ok {
			return &launcher.Error{Code: launcher.Invalid, Message: "There is no channel " + settings.Channel + "."}
		}
		if settings.Channel != s.state.Settings.Channel {
			s.state.Offer = nil
		}
		s.state.Settings = settings
		return nil
	})
}

func (s *StandIn) Allow(_ context.Context, core launcher.Core) error {
	return s.change(func() error {
		if len(core.PublicKey) != ed25519.PublicKeySize || core.Name == "" {
			return &launcher.Error{Code: launcher.Invalid, Message: "This is no name and key of a Core."}
		}
		s.remove(core.PublicKey)
		s.state.Cores = append(s.state.Cores, core)
		return nil
	})
}

func (s *StandIn) Deny(_ context.Context, key ed25519.PublicKey) error {
	return s.change(func() error {
		s.remove(key)
		for _, task := range s.tasks {
			*task = false
		}
		return nil
	})
}

func (s *StandIn) remove(key ed25519.PublicKey) {
	s.state.Cores = slices.DeleteFunc(slices.Clone(s.state.Cores), func(c launcher.Core) bool { return bytes.Equal(c.PublicKey, key) })
}
