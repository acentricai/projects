// Package launchertest has the tests that a launcher passes, and a stand-in for the
// tests of whatever talks to one.
package launchertest

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/internal/launcher"
)

// Setup is a launcher whose version v1.0.0 is installed and was never started, and
// what the tests do to it from outside.
type Setup struct {
	Service launcher.Service
	// Publish offers a version on a channel. How it behaves is up to kind. While a
	// launcher can't update yet, it is nil, and those tests are left out.
	Publish func(channel, version string, kind Kind)
	// Running is the version of Core that runs, or "".
	Running func() string
	// Kill ends Core as a crash would.
	Kill func()
	// Work starts a command of an agent and says whether it still runs.
	Work func() (running func() bool)
}

// Kind is how a version behaves.
type Kind int

const (
	Good     Kind = iota
	OneWay        // Works, and changes the data so that older versions can't read it.
	Refusing      // Can't change a copy of the data.
	Broken        // Doesn't get ready. The older version can go on.
	BrokenOneWay
)

// Run tests a launcher. open returns a new one each time.
func Run(t *testing.T, open func(*testing.T) Setup) {
	for _, c := range []struct {
		name    string
		updates bool
		test    func(*testing.T, Setup)
	}{
		{"start and stop", false, startStop}, {"wait for a change", false, wait}, {"crash", false, crash}, {"cores", false, cores},
		{"update", true, update}, {"one way", true, oneWay}, {"refusing update", true, refusing}, {"broken update", true, broken},
		{"way back", true, wayBack}, {"channels", true, channels},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := open(t)
			if c.updates && s.Publish == nil {
				t.Skip("no updates yet")
			}
			c.test(t, s)
		})
	}
}

// until waits for a state in which ok returns true.
func (s Setup) until(t *testing.T, what string, ok func(launcher.State) bool) launcher.State {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var last launcher.State
	for {
		state, err := s.Service.State(ctx, last.Revision)
		if err != nil {
			t.Fatalf("waiting until %s: %v, last state %+v", what, err, last)
		}
		if ok(state) {
			return state
		}
		last = state
	}
}

func in(p launcher.Phase) func(launcher.State) bool {
	return func(s launcher.State) bool { return s.Phase == p }
}

func (s Setup) started(t *testing.T) launcher.State {
	t.Helper()
	check(t, s.Service.Start(t.Context()))
	return s.until(t, "it runs", in(launcher.Running))
}

func (s Setup) offer(t *testing.T, version string, kind Kind) launcher.Offer {
	t.Helper()
	s.Publish("stable", version, kind)
	check(t, s.Service.Look(t.Context()))
	return *s.until(t, version+" is offered", func(s launcher.State) bool { return s.Offer != nil && s.Offer.Version == version }).Offer
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func refused(t *testing.T, err error, code launcher.Code) {
	t.Helper()
	var e *launcher.Error
	if !errors.As(err, &e) || e.Code != code || e.Message == "" {
		t.Fatalf("got the error %v, want %s", err, code)
	}
}

func startStop(t *testing.T, s Setup) {
	first, err := s.Service.State(t.Context(), 0)
	check(t, err)
	if first.Phase != launcher.Stopped || first.Version != "v1.0.0" || first.Address != "" || s.Running() != "" {
		t.Fatalf("%+v", first)
	}
	_, err = s.Service.Open(t.Context())
	refused(t, err, launcher.Conflict)

	state := s.started(t)
	if state.Address == "" || len(state.PublicKey) != ed25519.PublicKeySize || s.Running() != "v1.0.0" {
		t.Fatalf("%+v", state)
	}
	check(t, s.Service.Start(t.Context())) // It runs already.
	a, err := s.Service.Open(t.Context())
	check(t, err)
	b, err := s.Service.Open(t.Context())
	check(t, err)
	if a == "" || a == b {
		t.Fatal("an address to sign in works once", a, b)
	}

	working := s.Work()
	check(t, s.Service.Stop(t.Context()))
	s.until(t, "it has stopped", in(launcher.Stopped))
	if s.Running() != "" || working() {
		t.Fatal("something still runs", s.Running())
	}
	check(t, s.Service.Stop(t.Context()))
	if again := s.started(t); !again.PublicKey.Equal(state.PublicKey) {
		t.Fatal("Core has another key after a restart")
	}
}

func wait(t *testing.T, s Setup) {
	state := s.started(t)
	changed := make(chan launcher.State, 1)
	go func() {
		next, _ := s.Service.State(t.Context(), state.Revision)
		changed <- next
	}()
	select {
	case next := <-changed:
		if next.Revision == state.Revision {
			t.Fatal("it did not wait")
		}
	case <-time.After(50 * time.Millisecond):
		settings := state.Settings
		settings.AtLogin = !settings.AtLogin
		check(t, s.Service.Set(t.Context(), settings))
		if next := <-changed; next.Revision == state.Revision {
			t.Fatal("it missed the change")
		}
	}
}

func crash(t *testing.T, s Setup) {
	s.started(t)
	working := s.Work()
	s.Kill()
	s.until(t, "Core runs again", func(state launcher.State) bool { return state.Phase == launcher.Running && s.Running() == "v1.0.0" })
	if !working() {
		t.Fatal("a crash of Core ended a command")
	}
}

func update(t *testing.T, s Setup) {
	s.started(t)
	refused(t, s.Service.Update(t.Context(), "v1.1.0"), launcher.Conflict)
	offer := s.offer(t, "v1.1.0", Good)
	if offer.Size <= 0 || offer.OneWay || offer.Problem != "" {
		t.Fatalf("%+v", offer)
	}
	refused(t, s.Service.Update(t.Context(), "v1.2.0"), launcher.Conflict)
	working := s.Work()
	check(t, s.Service.Update(t.Context(), "v1.1.0"))
	state := s.until(t, "the new version runs", func(s launcher.State) bool { return s.Phase == launcher.Running && s.Version == "v1.1.0" })
	if state.Offer != nil || state.Update != nil || s.Running() != "v1.1.0" || !working() {
		t.Fatalf("%+v, %q, command: %v", state, s.Running(), working())
	}
	// An old list stays signed, so it must not lead back.
	s.Publish("stable", "v1.0.0", Good)
	check(t, s.Service.Look(t.Context()))
	if state, err := s.Service.State(t.Context(), 0); err != nil || state.Offer != nil {
		t.Fatalf("offers an older version: %+v, %v", state.Offer, err)
	}
}

func oneWay(t *testing.T, s Setup) {
	s.started(t)
	if offer := s.offer(t, "v1.1.0", OneWay); !offer.OneWay {
		t.Fatalf("%+v", offer)
	}
	check(t, s.Service.Update(t.Context(), "v1.1.0"))
	if state := s.until(t, "the new version runs", func(s launcher.State) bool { return s.Phase == launcher.Running && s.Version == "v1.1.0" }); state.Return {
		t.Fatal("offers the old data after an update that worked")
	}
}

// stays updates to a version that doesn't work, and expects that the old one runs.
func (s Setup) stays(t *testing.T, kind Kind) {
	t.Helper()
	s.started(t)
	s.offer(t, "v1.1.0", kind)
	working := s.Work()
	check(t, s.Service.Update(t.Context(), "v1.1.0"))
	state := s.until(t, "the update has failed", func(s launcher.State) bool {
		return s.Phase == launcher.Running && s.Offer != nil && s.Offer.Problem != ""
	})
	if state.Version != "v1.0.0" || state.Return || state.Update != nil || s.Running() != "v1.0.0" || !working() {
		t.Fatalf("%+v, %q, command: %v", state, s.Running(), working())
	}
	// A later version is another try.
	if offer := s.offer(t, "v1.1.1", Good); offer.Problem != "" {
		t.Fatalf("%+v", offer)
	}
	check(t, s.Service.Update(t.Context(), "v1.1.1"))
	s.until(t, "the later version runs", func(s launcher.State) bool { return s.Phase == launcher.Running && s.Version == "v1.1.1" })
}

func refusing(t *testing.T, s Setup) { s.stays(t, Refusing) }
func broken(t *testing.T, s Setup)   { s.stays(t, Broken) }

func wayBack(t *testing.T, s Setup) {
	s.started(t)
	refused(t, s.Service.Return(t.Context()), launcher.Conflict)
	s.offer(t, "v1.1.0", BrokenOneWay)
	check(t, s.Service.Update(t.Context(), "v1.1.0"))
	state := s.until(t, "the update has failed", in(launcher.Failed))
	if !state.Return || state.Problem == "" || s.Running() != "" {
		t.Fatalf("%+v, %q", state, s.Running())
	}
	refused(t, s.Service.Start(t.Context()), launcher.Conflict)
	check(t, s.Service.Return(t.Context()))
	state = s.until(t, "the previous version runs", in(launcher.Running))
	if state.Version != "v1.0.0" || state.Return || state.Problem != "" || s.Running() != "v1.0.0" {
		t.Fatalf("%+v, %q", state, s.Running())
	}
}

func channels(t *testing.T, s Setup) {
	s.started(t)
	s.Publish("nightly", "v1.2.0", Good)
	check(t, s.Service.Look(t.Context()))
	state, err := s.Service.State(t.Context(), 0)
	check(t, err)
	if state.Settings.Channel != "stable" || state.Offer != nil {
		t.Fatalf("offers a nightly without being asked: %+v", state)
	}
	refused(t, s.Service.Set(t.Context(), launcher.Settings{Channel: "other"}), launcher.Invalid)
	check(t, s.Service.Set(t.Context(), launcher.Settings{Channel: "nightly", AtLogin: true}))
	check(t, s.Service.Look(t.Context()))
	state = s.until(t, "the nightly is offered", func(s launcher.State) bool { return s.Offer != nil })
	if state.Offer.Version != "v1.2.0" || !state.Settings.AtLogin {
		t.Fatalf("%+v", state)
	}
}

func cores(t *testing.T, s Setup) {
	own := launcher.Core{Name: "This computer", PublicKey: s.started(t).PublicKey}
	key, _, err := ed25519.GenerateKey(nil)
	check(t, err)
	other := launcher.Core{Name: "Server", PublicKey: key}
	expect := func(want ...launcher.Core) {
		t.Helper()
		state, err := s.Service.State(t.Context(), 0)
		check(t, err)
		slices.SortFunc(state.Cores, func(a, b launcher.Core) int { return strings.Compare(a.Name, b.Name) })
		if !slices.EqualFunc(state.Cores, want, func(a, b launcher.Core) bool {
			return a.Name == b.Name && bytes.Equal(a.PublicKey, b.PublicKey)
		}) {
			t.Fatalf("got %+v, want %+v", state.Cores, want)
		}
	}
	expect() // Nobody has said yes, not even to our own Core.
	check(t, s.Service.Allow(t.Context(), own))
	check(t, s.Service.Allow(t.Context(), other))
	check(t, s.Service.Allow(t.Context(), own))
	expect(other, own)
	refused(t, s.Service.Allow(t.Context(), launcher.Core{Name: "Nobody"}), launcher.Invalid)
	working := s.Work()
	check(t, s.Service.Deny(t.Context(), own.PublicKey))
	check(t, s.Service.Deny(t.Context(), own.PublicKey))
	expect(other)
	if working() {
		t.Fatal("an agent that may no longer work here still does")
	}
}
