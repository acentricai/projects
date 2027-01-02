package machines_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/commands/bash"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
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

type registry struct {
	host      *linktest.Machine
	checked   chan struct{}
	reconnect chan struct{}
}

func (r registry) Machine(id.Host) (link.Machine, error) { return r.host, nil }
func (r registry) Ready(id.Host) (int64, bool)           { return 1, r.host.Info().Online }
func (r registry) Refresh(id.Host) error {
	r.reconnect <- struct{}{}
	return nil
}
func (r registry) Status(id.Host) (hosts.Status, error) {
	if r.host.Info().Online {
		return hosts.Status{Ready: true, Online: true}, nil
	}
	select {
	case r.checked <- struct{}{}:
	default:
	}
	return hosts.Status{Problem: "host_timeout", Generation: 1}, nil
}

func TestPaneAndBashJoinWake(t *testing.T) {
	t.Run("success", func(t *testing.T) { testJoinWake(t, nil) })
	t.Run("failed", func(t *testing.T) { testJoinWake(t, problem.Unavailable) })
}

func testJoinWake(t *testing.T, powerErr error) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	db := storetest.Open(t, events.Schema, places.Schema, machines.Schema, commands.Schema)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	r := registry{&linktest.Machine{}, make(chan struct{}, 8), make(chan struct{}, 8)}
	r.host.SetOnline(false)
	ms := machines.New(db, events.New(), r, placestest.Config())
	calls, finish := make(chan bool, 2), make(chan error, 1)
	place := ms.SetTestPower(t, calls, finish)
	check(db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO machines(place,id,host,token,environment) VALUES(?,'m','h','token','bx_owned')`, place)
		return err
	}))
	check(ms.Start(ctx, machines.Handlers{}))
	defer ms.Close()
	jobs := commands.New(db, ms)
	stopped := make(chan error, 1)
	go func() {
		stopped <- jobs.Run(ctx, commands.Handlers{Deliver: func(*store.Tx, commands.Status, commands.Notice) error { return nil }})
	}()
	defer func() {
		cancel()
		if err := <-stopped; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()

	// The first pane request is cancelled while Boat is waking. Other pane
	// requests (terminals and ports) and two agents share the same Machine.
	pane := func(ctx context.Context, done chan<- error) {
		l, err := ms.Acquire(ctx, "m")
		if err == nil {
			l.Release()
		}
		done <- err
	}
	first, stop := context.WithCancel(ctx)
	defer stop()
	aborted := make(chan error, 1)
	go pane(first, aborted)
	select {
	case active := <-calls:
		if !active {
			t.Fatal("expected wake")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	results := make(chan error, 4)
	go pane(ctx, results)
	go pane(ctx, results)
	for _, a := range []id.Agent{"a", "b"} {
		go func() {
			_, err := bash.New(jobs).Invoke(ctx, bash.Scope{Agent: a, Machine: "m", Run: "r"}, "call", []byte(`{"command":"true","wait":0}`), func(*store.Tx) error { return nil })
			results <- err
		}()
	}
	// Status is read inside each lease transaction. Queue a writer behind
	// all five so none can be admitted only after the Host is back online.
	for range 5 {
		select {
		case <-r.checked:
		case err := <-results:
			t.Fatal("early request completion", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	check(db.Write(ctx, func(*store.Tx) error { return nil }))
	stop()
	if err := <-aborted; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	st, err := ms.Status(ctx, "m")
	check(err)
	if st.Active != 4 || r.host.Starts() != 0 {
		t.Fatalf("waiting %d, started %d", st.Active, r.host.Starts())
	}
	want := 0
	finish <- powerErr
	if powerErr == nil {
		// Boat is awake before the Host is listening. The four remaining
		// requests should make a single reconnect attempt and share its wait.
		select {
		case <-r.reconnect:
		case err := <-results:
			t.Fatal("completed without Host", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		r.host.SetOnline(true)
		want = 2
	}
	for range 4 {
		err := <-results
		if powerErr == nil {
			check(err)
		} else if !errors.Is(err, problem.Unavailable) || err.Error() != "Could not wake the Machine. Try again." {
			t.Fatal("wrong wake failure", err)
		}
	}
	if r.host.Starts() != want || len(calls) != 0 || len(r.reconnect) != 0 {
		t.Fatalf("expected one wake and %d Bash launches", want)
	}
}
