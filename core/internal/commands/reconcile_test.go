package commands

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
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
	ctx := t.Context()
	host := &linktest.Machine{}
	f := open(t, host, Handlers{})
	st, err := f.s.Start(ctx, Spec{Key: "stop", Kind: Owner, Machine: f.m, Script: "sleep"}, nil)
	check(t, err)
	host.SetOnline(false)
	check(t, f.s.Stop(ctx, st.ID))
	f.stop()
	f.start(t, Handlers{})
	saved, err := f.s.Wait(ctx, st.ID, 0)
	check(t, err)
	if saved.Done() || !saved.StopRequested {
		t.Fatal(saved)
	}
	host.SetOnline(true)
	done := f.wait(t, st.ID)
	if done.Command.State != link.Stopped || done.Command.Result.StoppedBy != link.StopRequested || host.Starts() != 1 {
		t.Fatal(done)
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
