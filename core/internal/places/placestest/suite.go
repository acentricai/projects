// Package placestest has the tests that every kind of place passes, and stand-ins
// for the tests of other modules.
package placestest

import (
	"context"
	"crypto/ed25519"
	"errors"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
)

// Setup is an empty place, and what the tests do to it from outside. A function that
// is nil can't happen at this kind of place, and its tests are left out.
type Setup struct {
	Service places.Service
	// Options are what Create gets, such as a folder of its own for this key.
	Options func(key string) places.Options
	// Count says how many Machines exist.
	Count func() int
	// Running is the version of our program on a Machine, or "" if none runs.
	Running func(id string) string

	RejectStop func()          // The next stop fails, leaving the Machine alone.
	LoseResume func()          // The next resume succeeds, but cannot confirm freshness.
	Lose       func()          // Creates the next Machine, but loses the answer.
	Sleep      func(id string) // Puts a Machine to sleep.
	Cut        func(away bool) // Takes the computer off the network, or brings it back.
	Refuse     func()          // Makes the credential invalid.
}

// Run tests one kind of place. open returns a new one each time.
func Run(t *testing.T, open func(*testing.T) Setup) {
	for _, c := range []struct {
		name string
		test func(*testing.T, Setup)
	}{
		{"create", create}, {"lost answer", lost}, {"other key", otherKey}, {"delete", remove},
		{"sleep", sleep}, {"install", install}, {"away", away}, {"refused", refused},
		{"templates", templates}, {"restart", restart},
		{"restart after crash", func(t *testing.T, s Setup) { runRestart(t, s, true, nil) }},
		{"stop failed", func(t *testing.T, s Setup) {
			if s.RejectStop == nil {
				t.Skip()
			}
			s.RejectStop()
			runRestart(t, s, false, problem.Conflict)
		}},
		{"fresh start unconfirmed", func(t *testing.T, s Setup) {
			if s.LoseResume == nil {
				t.Skip()
			}
			s.LoseResume()
			runRestart(t, s, false, problem.Unavailable)
		}},
	} {
		t.Run(c.name, func(t *testing.T) { c.test(t, open(t)) })
	}
}

func (s Setup) create(t *testing.T, key string) places.Ref {
	t.Helper()
	r := places.Ref{Key: key, Asked: time.Now()}
	id, err := s.Service.Create(t.Context(), r, s.options(key))
	if err != nil || id == "" {
		t.Fatalf("create: %q, %v", id, err)
	}
	r.ID = id
	s.wake(t, r)
	return r
}

func (s Setup) options(key string) places.Options {
	if s.Options == nil {
		return places.Options{}
	}
	return s.Options(key)
}

func (s Setup) wake(t *testing.T, r places.Ref) {
	t.Helper()
	check(t, s.Service.KeepAwake(t.Context(), r, time.Minute, true))
	s.expect(t, r, places.Awake)
}

func (s Setup) expect(t *testing.T, r places.Ref, want places.State) {
	t.Helper()
	if got, err := s.Service.State(t.Context(), r); got != want || err != nil {
		t.Fatalf("state: %q, %v, want %q", got, err, want)
	}
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func refusal(t *testing.T, err error, want ...problem.Kind) {
	t.Helper()
	for _, k := range want {
		if errors.Is(err, k) {
			return
		}
	}
	t.Fatalf("got the error %v, want %v", err, want)
}

func create(t *testing.T, s Setup) {
	info, err := s.Service.Check(t.Context())
	if err != nil || info.Owner == "" {
		t.Fatal(info, err)
	}
	a := s.create(t, "key-a")
	again, err := s.Service.Create(t.Context(), places.Ref{Key: a.Key, Asked: a.Asked}, s.options(a.Key))
	if err != nil || again != a.ID {
		t.Fatalf("the same key gave %q and %q, %v", a.ID, again, err)
	}
	b := s.create(t, "key-b")
	if a.ID == b.ID || s.Count() != 2 {
		t.Fatal("two keys need two Machines", a, b, s.Count())
	}
}

func lost(t *testing.T, s Setup) {
	if s.Lose == nil {
		t.Skip()
	}
	r := places.Ref{Key: "key", Asked: time.Now()}
	s.Lose()
	if _, err := s.Service.Create(t.Context(), r, s.options(r.Key)); err == nil {
		t.Fatal("the answer was not lost")
	}
	s.create(t, r.Key)
	if s.Count() != 1 {
		t.Fatal("asking again made another Machine")
	}
	// Or nobody asks again, and it has to go.
	r.Key = "key-2"
	s.Lose()
	if _, err := s.Service.Create(t.Context(), r, s.options(r.Key)); err == nil {
		t.Fatal("the answer was not lost")
	}
	check(t, s.Service.Delete(t.Context(), r))
	if s.Count() != 1 {
		t.Fatal("a Machine without a known ID was left behind")
	}
}

// A mix-up in Core must not reach a Machine that belongs to somebody else.
func otherKey(t *testing.T, s Setup) {
	a, b := s.create(t, "key-a"), s.create(t, "key-b")
	mixed := places.Ref{Key: a.Key, Asked: a.Asked, ID: b.ID}
	if state, err := s.Service.State(t.Context(), mixed); err == nil {
		t.Fatal("showed the Machine of another key", state)
	}
	wanted := []problem.Kind{problem.Conflict, problem.NotFound}
	refusal(t, s.Service.KeepAwake(t.Context(), mixed, time.Minute, true), wanted...)
	refusal(t, s.Service.Delete(t.Context(), mixed), wanted...)
	s.expect(t, a, places.Awake)
	s.expect(t, b, places.Awake)
}

func remove(t *testing.T, s Setup) {
	a, b := s.create(t, "key-a"), s.create(t, "key-b")
	check(t, s.Service.Delete(t.Context(), a))
	check(t, s.Service.Delete(t.Context(), a))
	s.expect(t, a, places.Gone)
	refusal(t, s.Service.KeepAwake(t.Context(), a, time.Minute, true), problem.NotFound)
	s.expect(t, b, places.Awake)
	if s.Count() != 1 {
		t.Fatal(s.Count())
	}
}

func sleep(t *testing.T, s Setup) {
	if s.Sleep == nil {
		t.Skip()
	}
	r := s.create(t, "key")
	s.Sleep(r.ID)
	s.expect(t, r, places.Asleep)
	check(t, s.Service.KeepAwake(t.Context(), r, time.Minute, false))
	s.expect(t, r, places.Asleep) // Only real work wakes a Machine.
	s.wake(t, r)
}

func install(t *testing.T, s Setup) {
	info, err := s.Service.Check(t.Context())
	check(t, err)
	r := s.create(t, "key")
	var hosts []places.Host
	accept := func(_ context.Context, h places.Host) error { hosts = append(hosts, h); return nil }
	version := func(v string) string {
		if info.Version != "" {
			return info.Version
		}
		return v
	}
	check(t, s.Service.Install(t.Context(), r, places.Program{Version: "v0.0.1", Accept: accept}))
	address, err := s.Service.Address(t.Context(), r)
	check(t, err)
	if len(hosts) != 1 || len(hosts[0].Key) != ed25519.PublicKeySize || hosts[0].Address != address || s.Running(r.ID) != version("v0.0.1") {
		t.Fatal(hosts, address, s.Running(r.ID))
	}

	// Core does not want the new one, so the old one goes on.
	no := errors.New("it does not answer")
	err = s.Service.Install(t.Context(), r, places.Program{Version: "v0.0.2", Accept: func(context.Context, places.Host) error { return no }})
	if !errors.Is(err, no) || s.Running(r.ID) != version("v0.0.1") {
		t.Fatal(err, s.Running(r.ID))
	}

	check(t, s.Service.Install(t.Context(), r, places.Program{Version: "v0.0.2", Accept: accept}))
	if len(hosts) != 2 || !hosts[0].Key.Equal(hosts[1].Key) || s.Running(r.ID) != version("v0.0.2") {
		t.Fatal(hosts, s.Running(r.ID))
	}

	other := s.create(t, "key-2")
	check(t, s.Service.Install(t.Context(), other, places.Program{Version: "v0.0.2", Accept: accept}))
	if hosts[2].Key.Equal(hosts[0].Key) {
		t.Fatal("two Machines have the same key")
	}
}

func away(t *testing.T, s Setup) {
	if s.Cut == nil {
		t.Skip()
	}
	r := s.create(t, "key")
	s.Cut(true)
	s.expect(t, r, places.Away)
	refusal(t, s.Service.KeepAwake(t.Context(), r, time.Minute, true), problem.Offline)
	refusal(t, s.Service.Delete(t.Context(), r), problem.Offline)
	s.Cut(false)
	s.expect(t, r, places.Awake)
}

func refused(t *testing.T, s Setup) {
	if s.Refuse == nil {
		t.Skip()
	}
	r := s.create(t, "key")
	s.Refuse()
	_, err := s.Service.Check(t.Context())
	refusal(t, err, problem.Denied)
	_, err = s.Service.State(t.Context(), r)
	refusal(t, err, problem.Denied)
	refusal(t, s.Service.Delete(t.Context(), r), problem.Denied)
}

func templates(t *testing.T, s Setup) {
	p, ok := s.Service.(places.Templates)
	if !ok {
		t.Skip()
	}
	_, err := p.Saved(t.Context(), "tools-1")
	refusal(t, err, problem.NotFound)
	_, err = s.Service.Create(t.Context(), places.Ref{Key: "early", Asked: time.Now()}, places.Options{Template: "tools-1"})
	refusal(t, err, problem.Invalid, problem.NotFound)

	r := s.create(t, "builder")
	var output string
	keep := func(s string) error { output = s; return nil }
	check(t, p.Run(t.Context(), r, "echo ready $TOKEN", map[string]string{"TOKEN": "hidden-value"}, keep))
	if output != "ready [redacted]\n" {
		t.Fatalf("output: %q", output)
	}
	var exit places.ExitError
	if err := p.Run(t.Context(), r, "exit 3", nil, keep); !errors.As(err, &exit) || exit.Code != 3 {
		t.Fatal(err)
	}

	check(t, p.Save(t.Context(), r, "tools-1"))
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		progress, err := p.Saved(t.Context(), "tools-1")
		check(t, err)
		if progress == places.Saved {
			break
		}
		if progress != places.Saving || time.Since(start) > 10*time.Second {
			t.Fatal(progress)
		}
	}
	check(t, s.Service.Delete(t.Context(), r))
	id, err := s.Service.Create(t.Context(), places.Ref{Key: "member", Asked: time.Now()}, places.Options{Template: "tools-1"})
	if err != nil || id == "" {
		t.Fatal(id, err)
	}
	check(t, p.Forget(t.Context(), "tools-1"))
	check(t, p.Forget(t.Context(), "tools-1"))
	_, err = p.Saved(t.Context(), "tools-1")
	refusal(t, err, problem.NotFound)
}

func restart(t *testing.T, s Setup) { runRestart(t, s, false, nil) }

func runRestart(t *testing.T, s Setup, replay bool, want error) {
	p, ok := s.Service.(places.Restarter)
	if !ok {
		t.Skip()
	}
	r := s.create(t, "key")
	step := ""
	repeated := false
	for range 100 {
		next, err := p.Restart(t.Context(), r, step)
		if replay && next != "" && next != step {
			check(t, err)
			// Core lost the answer. Replaying a successful resume may
			// find it awake without proof of a fresh start.
			next, err = p.Restart(t.Context(), r, step)
			repeated = true
			if next == "" && err == nil {
				t.Fatal("a repeated step ended the restart early")
			}
		}
		if next == "" {
			if !errors.Is(err, want) && !(repeated && errors.Is(err, problem.Unavailable)) {
				t.Fatalf("restart: got %v, want %v", err, want)
			}
			s.expect(t, r, places.Awake)
			if s.Count() != 1 {
				t.Fatal("a restart made another Machine")
			}
			return
		}
		check(t, err)
		if next == step {
			time.Sleep(10 * time.Millisecond)
		}
		step = next
	}
	t.Fatal("the restart did not end")
}
