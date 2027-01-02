package commands

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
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

// Stop Core at the barrier, not the Host. Reopening the database with a
// fresh service drops every in-memory lease, signal, and pending launch.
func TestCrashRecovery(t *testing.T) {
	for _, tc := range []struct {
		point  string
		starts int
		want   link.CommandState
	}{
		{"commands/start/before-claim", 0, ""},
		{"commands/start/after-claim", 0, link.Lost},
		{"commands/dispatch/before-send", 0, link.Lost},
		{"commands/dispatch/after-send", 1, link.Exited},
		{"commands/observe/before-wait", 1, link.Exited},
		{"commands/observe/after-wait", 1, link.Exited},
		{"commands/deliver/before-commit", 1, link.Exited},
		{"commands/deliver/after-commit", 1, link.Exited},
	} {
		t.Run(tc.point, func(t *testing.T) {
			ctx := t.Context()
			host := &linktest.Machine{}
			output := "start" + strings.Repeat(".", 32000) + "end"
			notices := make(chan Notice, 4)
			h := Handlers{Deliver: func(tx *store.Tx, st Status, n Notice) error {
				tx.AfterCommit(func() { notices <- n })
				return nil
			}}
			if tc.point == "commands/dispatch/after-send" {
				host.AfterStart = func(context.Context, link.CommandID) error { return link.ErrOffline }
			}
			f := open(t, host, h)
			s := f.s
			reached, release := faulttest.Block(t, tc.point)
			q := Spec{Key: "tool", Kind: AgentBash, Machine: f.m, Agent: "a", Script: "print"}
			done := make(chan struct{})
			go func() {
				defer close(done)
				st, err := s.Start(ctx, q, allow)
				if err != nil {
					return
				}
				if strings.Contains(tc.point, "deliver") || strings.Contains(tc.point, "after-wait") {
					host.Finish(st.Command.ID, 0, output)
				}
				if strings.Contains(tc.point, "deliver") {
					if _, err := s.ResolveTool(st.ID, Immediate); err != nil {
						t.Error(err)
					}
				}
			}()
			receive(t, reached)
			f.cancel()
			release()
			receive(t, done)
			f.stop()
			if tc.point == "commands/deliver/after-commit" && len(notices) != 1 {
				t.Fatal("delivery did not commit")
			}
			f.start(t, h)
			var st Status
			err := f.db.Read(ctx, func(tx *store.Tx) error { var err error; st, err = f.s.Lookup(tx, q.Key); return err })
			if tc.want == "" {
				if !errors.Is(err, problem.NotFound) || host.Starts() != 0 {
					t.Fatal(st, err)
				}
				return
			}
			check(t, err)
			if !st.Done() && !strings.Contains(tc.point, "after-wait") {
				if err := f.db.Write(ctx, func(tx *store.Tx) error { return f.s.machines.Remove(tx, st.Machine) }); !errors.Is(err, problem.Conflict) {
					t.Fatal("lost command lease", err)
				}
				host.Finish(st.Command.ID, 0, output)
			}
			result := f.wait(t, st.ID)
			if result.Command.State != tc.want || host.Starts() != tc.starts {
				t.Fatal(result.Command.State, host.Starts())
			}
			n := receive(t, notices)
			if n.Key != "bash-result:"+string(st.ID) || n.Ref != "b1" {
				t.Fatal("wrong notice")
			}
			if tc.want == link.Exited {
				if n.Exit != "0" || !strings.HasPrefix(n.Output, "start") || !strings.HasSuffix(n.Output, "end") || !strings.Contains(n.Output, "bytes omitted") {
					t.Fatal("bad completion")
				}
				r, err := f.s.OpenOutput(ctx, st.ID, link.OutputOptions{})
				check(t, err)
				full, err := io.ReadAll(r)
				check(t, err)
				check(t, r.Close())
				if string(full) != output {
					t.Fatal("missing output")
				}
			} else if !strings.Contains(n.Status, "unknown") {
				t.Fatal("misreported missing result")
			}
			result, err = f.s.Wait(ctx, st.ID, 0)
			check(t, err)
			if !result.Acked || len(notices) != 0 {
				t.Fatal("ack not atomic with notice")
			}
		})
	}
}

func TestCommandOfflineStop(t *testing.T) {
	for _, tc := range []string{"observing", "recovering"} {
		t.Run(tc, func(t *testing.T) {
			ctx := t.Context()
			host := &linktest.Machine{}
			f := open(t, host, Handlers{})
			var reached <-chan struct{}
			var release func()
			if tc == "observing" {
				reached, release = faulttest.Block(t, "commands/observe/before-wait")
				defer release()
			}
			st, err := f.s.Start(ctx, Spec{Key: "stop", Kind: Owner, Machine: f.m, Script: "sleep"}, nil)
			check(t, err)
			if tc == "observing" {
				receive(t, reached)
			}
			host.SetOnline(false)
			check(t, f.s.Stop(ctx, st.ID))
			if tc == "recovering" {
				f.stop()
				reached, release = faulttest.Block(t, "commands/observe/before-wait")
				f.start(t, Handlers{})
				defer release()
				receive(t, reached)
			}
			saved, err := f.s.Wait(ctx, st.ID, 0)
			check(t, err)
			if saved.Done() || !saved.StopRequested {
				t.Fatal(saved)
			}
			// The stop attempt failed offline. Reconnect before WaitCommand can
			// find a running job and spend the entire long poll waiting for it.
			host.SetOnline(true)
			release()
			done := f.wait(t, st.ID)
			if done.Command.State != link.Stopped || done.Command.Result.StoppedBy != link.StopRequested || host.Starts() != 1 {
				t.Fatal(done)
			}
		})
	}
}

func TestMissingAndRejected(t *testing.T) {
	ctx := t.Context()
	host := &linktest.Machine{BeforeStart: func(context.Context, link.CommandID) error { return link.ErrDenied }}
	f := open(t, host, Handlers{})
	st, err := f.s.Start(ctx, Spec{Key: "denied", Kind: Owner, Machine: f.m, Script: "true"}, nil)
	check(t, err)
	if !st.Done() || st.Command.State != Failed || st.Problem != "denied" {
		t.Fatal(st)
	}
	check(t, f.s.Forget(ctx, st.ID))
}

func TestDeliveryRollbackAndOrdering(t *testing.T) {
	ctx := t.Context()
	host := &linktest.Machine{}
	notices := make(chan id.Command, 4)
	var attempts atomic.Int32
	h := Handlers{Deliver: func(tx *store.Tx, st Status, n Notice) error {
		tx.AfterCommit(func() { notices <- st.ID })
		if st.Agent == "a" && attempts.Add(1) == 1 {
			return problem.Busy
		}
		return nil
	}}
	f := open(t, host, h)
	var ids []id.Command
	for i, agent := range []id.Agent{"a", "a", "b"} {
		q := Spec{Key: string(rune('a' + i)), Kind: AgentBash, Agent: agent, Machine: f.m, Script: "true"}
		st, err := f.s.Start(ctx, q, allow)
		check(t, err)
		ids = append(ids, st.ID)
		host.Finish(st.Command.ID, 0, "")
		f.wait(t, st.ID)
	}
	// Undecided on restart means background, even for an already-known exit.
	f.stop()
	f.start(t, h)
	for _, want := range []id.Command{ids[2], ids[0], ids[1]} {
		if got := receive(t, notices); got != want {
			t.Fatalf("delivered %s, expected %s", got, want)
		}
	}
	if attempts.Load() != 3 {
		t.Fatal("lost or repeated notice")
	}
}

type machinePair map[id.Host]*linktest.Machine

func (r machinePair) Ready(h id.Host) (int64, bool)           { return 1, r[h].Info().Online }
func (r machinePair) Machine(h id.Host) (link.Machine, error) { return r[h], nil }

func TestUnansweredDispatchIsolated(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	stalled := &linktest.Machine{}
	stalled.AfterStart = func(ctx context.Context, _ link.CommandID) error {
		close(entered)
		select {
		case <-ctx.Done():
		case <-release:
		}
		stalled.SetOnline(false)
		return context.DeadlineExceeded
	}
	normal := &linktest.Machine{}
	db := storetest.Open(t, events.Schema, places.Schema, machines.Schema, Schema)
	ms := machines.New(db, events.New(), machinePair{"stalled": stalled, "normal": normal}, placestest.Config())
	var a, b id.Machine
	ctx, cancel := context.WithCancel(t.Context())
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		var err error
		if a, err = ms.Attach(tx, "stalled"); err != nil {
			return err
		}
		b, err = ms.Attach(tx, "normal")
		return err
	}))
	s := New(db, ms)
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, Handlers{}) }()
	defer func() { cancel(); receive(t, done) }()
	receive(t, s.ready)
	q := Spec{Machine: a, Kind: Owner, Script: "first", Key: "a"}
	first := make(chan Status, 1)
	go func() { st, _ := s.Start(ctx, q, nil); first <- st }()
	receive(t, entered)
	other := make(chan Status, 1)
	go func() {
		st, _ := s.Start(ctx, Spec{Machine: b, Kind: Owner, Script: "second", Key: "b"}, nil)
		other <- st
	}()
	if st := receive(t, other); st.ID == "" || normal.Starts() != 1 {
		t.Fatal(st)
	}
	close(release)
	st := receive(t, first)
	if st.Problem != OutcomeUnknown || !strings.Contains(s.Running(ctx, st).Result.Text, "Do not repeat") {
		t.Fatal(st)
	}
	replay, err := s.Start(ctx, q, nil)
	check(t, err)
	if replay.ID != st.ID || stalled.Starts() != 1 {
		t.Fatal(replay)
	}
	stalled.SetOnline(true)
	stalled.Finish(st.Command.ID, 0, "done")
	final, err := s.Wait(ctx, st.ID, 5*time.Second)
	check(t, err)
	if final.Command.State != link.Exited || final.Problem != "" || stalled.Starts() != 1 {
		t.Fatal(final)
	}
}

func TestRestartRetiresClaims(t *testing.T) {
	ctx := t.Context()
	host := &linktest.Machine{}
	f := open(t, host, Handlers{})
	q := Spec{Machine: f.m, Kind: Owner, Key: "already-running", Script: "sleep"}
	first, err := f.s.Start(ctx, q, nil)
	check(t, err)
	q.Key = "stalled"
	reached, release := faulttest.Block(t, "commands/dispatch/before-send")
	pending := make(chan Status, 1)
	go func() { st, _ := f.s.Start(ctx, q, nil); pending <- st }()
	receive(t, reached)
	check(t, f.db.Write(ctx, func(tx *store.Tx) error { return f.s.InterruptMachine(tx, f.m, machines.Restarting) }))
	release()
	second := receive(t, pending)
	host.Finish(first.Command.ID, 0, "late")
	for _, st := range []Status{first, second} {
		final := f.wait(t, st.ID)
		if final.Command.State != link.Lost || final.Problem != OutcomeUnknown {
			t.Fatal(final)
		}
	}
	replay, err := f.s.Start(ctx, q, nil)
	check(t, err)
	if replay.ID != second.ID || host.Starts() != 1 {
		t.Fatal(replay)
	}
}

func TestRestartNotice(t *testing.T) {
	for _, next := range []machines.State{machines.Restarting, machines.Removing} {
		t.Run(string(next), func(t *testing.T) {
			ctx := t.Context()
			delivered := make(chan Notice, 1)
			h := Handlers{Deliver: func(tx *store.Tx, _ Status, n Notice) error {
				tx.AfterCommit(func() { delivered <- n })
				return nil
			}}
			f := open(t, &linktest.Machine{}, h)
			st, err := f.s.Start(ctx, Spec{Key: "tool", Kind: AgentBash, Machine: f.m, Agent: "a", Script: "sleep"}, allow)
			check(t, err)
			check(t, f.db.Write(ctx, func(tx *store.Tx) error { return f.s.InterruptMachine(tx, f.m, next) }))
			// Recover the now-finished command as a background notice after Core restarts.
			f.stop()
			f.start(t, h)
			notice := receive(t, delivered)
			inline := f.s.Finished(ctx, f.wait(t, st.ID)).Result.Text
			for _, msg := range []string{notice.Status, inline} {
				if !strings.Contains(msg, "Outcome unknown") || strings.Contains(msg, "owner requested a restart") != (next == machines.Restarting) {
					t.Fatal(msg)
				}
			}
		})
	}
}

type droppingHost struct {
	*linktest.Machine
	checked chan struct{}
}

func (h *droppingHost) Info() link.Info {
	info := h.Machine.Info()
	if !info.Online {
		select {
		case h.checked <- struct{}{}:
		default:
		}
	}
	return info
}

// The route disconnects after the receipt commits but before dispatch. No
// request has reached the Host so we can wait for it without replaying work.
func TestDisconnectBeforeSend(t *testing.T) {
	t.Run("send", func(t *testing.T) { disconnectBeforeSend(t, false) })
	t.Run("stop", func(t *testing.T) { disconnectBeforeSend(t, true) })
}

func disconnectBeforeSend(t *testing.T, stop bool) {
	host := &droppingHost{&linktest.Machine{}, make(chan struct{}, 1)}
	f := open(t, host, Handlers{})
	reached, release := faulttest.Block(t, "commands/dispatch/before-send")
	defer release()
	q := Spec{Machine: f.m, Kind: Automation, Key: "cold", Agent: "a", Script: "true"}
	started := make(chan Status, 1)
	go func() { st, _ := f.s.Start(t.Context(), q, allow); started <- st }()
	receive(t, reached)
	host.SetOnline(false)
	release()
	select {
	case st := <-started:
		t.Fatalf("did not wait to send: %s (%s)", st.Command.State, st.Problem)
	case <-host.checked:
	case <-time.After(5 * time.Second):
		t.Fatal("not waiting to reconnect")
	}
	if stop {
		all, err := f.s.List(t.Context(), f.m)
		check(t, err)
		check(t, f.s.Stop(t.Context(), all[0].ID))
	}
	host.SetOnline(true)
	st := receive(t, started)
	if stop {
		if host.Starts() != 0 || st.Command.State != link.Stopped {
			t.Fatal(st, host.Starts())
		}
		return
	}
	if host.Starts() != 1 || st.Command.State != link.Running {
		t.Fatal(st, host.Starts())
	}
	host.Finish(st.Command.ID, 0, "")
	f.wait(t, st.ID)
}

type interruptedLaunch struct {
	*linktest.Machine
	calls atomic.Int32
}

func (h *interruptedLaunch) Bash(ctx context.Context, script string, opts link.RunOptions) (link.Command, error) {
	if h.calls.Add(1) == 1 {
		return link.Command{}, link.ErrNotSent
	}
	return h.Machine.Bash(ctx, script, opts)
}

func TestOnlyRetryUnsent(t *testing.T) {
	host := &interruptedLaunch{Machine: &linktest.Machine{AfterStart: func(context.Context, link.CommandID) error { return link.ErrOffline }}}
	f := open(t, host, Handlers{})
	q := Spec{Machine: f.m, Kind: Automation, Key: "retry", Agent: "a", Script: "true"}
	st, err := f.s.Start(t.Context(), q, allow)
	check(t, err)
	if host.Starts() != 1 {
		t.Fatal("wrong start count", host.Starts())
	}
	host.Finish(st.Command.ID, 0, "once")
	done := f.wait(t, st.ID)
	if host.calls.Load() != 2 || done.Command.State != link.Exited || string(done.Command.Result.Tail) != "once" {
		t.Fatal(done, host.calls.Load())
	}
}
