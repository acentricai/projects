package bash

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/linktest"
)

type registry struct{ host link.Machine }

func (r registry) Ready(id.Host) (int64, bool)           { return 1, true }
func (r registry) Machine(id.Host) (link.Machine, error) { return r.host, nil }

func TestBash(t *testing.T) {
	ctx := t.Context()
	db := storetest.Open(t, events.Schema, places.Schema, machines.Schema, commands.Schema)
	host := &linktest.Machine{}
	launched := make(chan link.CommandID, 4)
	host.AfterStart = func(_ context.Context, c link.CommandID) error {
		if host.Starts() <= 2 {
			host.Finish(c, 17, "failure")
		} else {
			launched <- c
		}
		return nil
	}
	ms := machines.New(db, events.New(), registry{host}, placestest.Config())
	scope := Scope{Agent: "a", Run: "turn"}
	if err := db.Write(ctx, func(tx *store.Tx) error { var err error; scope.Machine, err = ms.Attach(tx, "h"); return err }); err != nil {
		t.Fatal(err)
	}
	jobs := commands.New(db, ms)
	s := New(jobs)
	notices := make(chan commands.Notice, 4)
	done := make(chan error, 1)
	run, stop := context.WithCancel(ctx)
	go func() {
		done <- jobs.Run(run, commands.Handlers{Deliver: func(tx *store.Tx, st commands.Status, n commands.Notice) error {
			tx.AfterCommit(func() { notices <- n })
			return nil
		}})
	}()
	defer func() {
		stop()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	claim := func(*store.Tx) error { return nil }
	inline, err := s.Invoke(ctx, scope, "1", []byte(`{"command":"exit 17"}`), claim)
	if err != nil || inline.Ref != "b1" || inline.Notify || inline.Background || !inline.Result.IsError || !strings.HasSuffix(inline.Result.Text, "failure") {
		t.Fatal(inline, err)
	}
	detached, err := s.Invoke(ctx, scope, "2", []byte(`{"command":"exit 17","wait":0}`), claim)
	if err != nil || !detached.Background || !detached.Notify || detached.Ref != "b2" {
		t.Fatal(detached, err)
	}
	again, err := s.Invoke(ctx, scope, "2", []byte(`{"command":"exit 17","wait":10}`), claim)
	if err != nil || again.ID != detached.ID || !again.Background || host.Starts() != 2 {
		t.Fatal(again, err)
	}
	if _, err := s.Invoke(ctx, scope, "2", []byte(`{"command":"true"}`), claim); !errors.Is(err, problem.Conflict) {
		t.Fatal(err)
	}
	select {
	case n := <-notices:
		if n.Ref != "b2" || n.Exit != "17" || n.Output != "failure" {
			t.Fatal(n)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no notice")
	}

	// Steering before dispatch does nothing; after dispatch it only detaches.
	wait, cancel := context.WithCancel(ctx)
	defer cancel()
	receipt := make(chan commands.Receipt, 1)
	go func() {
		r, err := s.Invoke(wait, scope, "3", []byte(`{"command":"sleep"}`), claim)
		if err != nil {
			t.Error(err)
		}
		receipt <- r
	}()
	var native link.CommandID
	select {
	case native = <-launched:
	case <-time.After(3 * time.Second):
		t.Fatal("not launched")
	}
	cancel()
	select {
	case r := <-receipt:
		if !r.Notify || !r.Background || r.Ref != "b3" {
			t.Fatal(r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("steering did not release wait")
	}
	if _, err := s.Invoke(wait, scope, "4", []byte(`{"command":"sleep"}`), claim); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	host.Finish(native, 0, "still running")
	select {
	case n := <-notices:
		if n.Ref != "b3" || n.Exit != "0" || n.Output != "still running" || host.Starts() != 3 {
			t.Fatal(n)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no notice")
	}
}
