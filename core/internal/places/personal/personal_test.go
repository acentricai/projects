package personal

import (
	"errors"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/linktest"
)

type host struct {
	linktest.Machine
	version string
}

func (h *host) Info() link.Info {
	info := h.Machine.Info()
	info.DaemonVersion = h.version
	return info
}

type hosts struct{ current *host }

func (h *hosts) Machine(which id.Host) (link.Machine, error) {
	if which != "h" || h.current == nil {
		return nil, problem.NotFound
	}
	return h.current, nil
}

func TestEnrollment(t *testing.T) {
	ctx := t.Context()
	h := &hosts{&host{version: "host/v1.2.3"}}
	var p places.Service = New("m", "h", h)
	r := places.Ref{Key: "m", ID: "h"}
	info, err := p.Check(ctx)
	if err != nil || info.Owner != "fake" || info.Version != "v1.2.3" || info.Computer == nil || info.Computer.System != "linux/amd64" {
		t.Fatal(info, err)
	}
	if state, err := p.State(ctx, r); err != nil || state != places.Awake {
		t.Fatal(state, err)
	}
	if err := p.KeepAwake(ctx, r, time.Minute, true); err != nil {
		t.Fatal(err)
	}
	if a, err := p.Address(ctx, r); err != nil || a != "" {
		t.Fatal(a, err)
	}
	h.current.SetOnline(false)
	if state, err := p.State(ctx, r); err != nil || state != places.Away {
		t.Fatal(state, err)
	}
	if _, err := p.Check(ctx); !errors.Is(err, problem.Offline) {
		t.Fatal(err)
	}
	for _, wake := range []bool{false, true} {
		if err := p.KeepAwake(ctx, r, time.Minute, wake); !errors.Is(err, problem.Offline) {
			t.Fatal(err)
		}
	}
	h.current = nil
	if state, err := p.State(ctx, r); err != nil || state != places.Away {
		t.Fatal(state, err)
	}
	h.current = &host{version: "dev"}
	if info, err := p.Check(ctx); err != nil || info.Version != "dev" {
		t.Fatal(info, err)
	}
}

func TestOnlyItsExistingMachine(t *testing.T) {
	ctx := t.Context()
	h := &hosts{new(host)}
	var p places.Service = New("m", "h", h)
	r := places.Ref{Key: "m", ID: "h"}
	for _, other := range []places.Ref{{Key: "other", ID: "h"}, {Key: "m", ID: "other"}} {
		_, state := p.State(ctx, other)
		_, address := p.Address(ctx, other)
		for _, err := range []error{state, address, p.KeepAwake(ctx, other, time.Minute, true), p.Delete(ctx, other)} {
			if !errors.Is(err, problem.Conflict) {
				t.Fatalf("accepted %v: %v", other, err)
			}
		}
	}
	if _, err := p.Create(ctx, places.Ref{Key: "new"}, places.Options{}); !errors.Is(err, problem.Invalid) {
		t.Fatal(err)
	}
	if err := p.Install(ctx, r, places.Program{}); !errors.Is(err, problem.Invalid) {
		t.Fatal(err)
	}
	if _, ok := p.(places.Restarter); ok {
		t.Fatal("offered restart")
	}
	if _, ok := p.(places.Templates); ok {
		t.Fatal("offered templates")
	}
	for range 2 {
		if err := p.Delete(ctx, r); err != nil || h.current.Starts() != 0 {
			t.Fatal("deletion must leave the computer alone", err)
		}
	}
}
