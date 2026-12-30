package automations

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/linktest"
)

type registry struct{ host link.Machine }

func (r registry) Ready(id.Host) (int64, bool)           { return 1, true }
func (r registry) Machine(id.Host) (link.Machine, error) { return r.host, nil }

type testHost struct {
	*linktest.Machine
	check func(string, link.RunOptions)
}

func (h *testHost) Bash(ctx context.Context, script string, opts link.RunOptions) (link.Command, error) {
	if h.check != nil {
		h.check(script, opts)
	}
	return h.Machine.Bash(ctx, script, opts)
}

type dispatchOffice struct {
	*office
	host     *testHost
	machines *machines.Service
}

func dispatchFixture(t *testing.T) *dispatchOffice {
	t.Helper()
	o := fixture(t)
	h := &testHost{Machine: new(linktest.Machine)}
	ms := machines.New(o.db, o.log, registry{h})
	o.jobs = commands.New(o.db, ms)
	o.ready = ms.Ready
	return &dispatchOffice{o, h, ms}
}

func (o *office) runCommands() {
	ctx, cancel := context.WithCancel(o.t.Context())
	done := make(chan error, 1)
	go func() { done <- o.jobs.Run(ctx, commands.Handlers{}) }()
	o.t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			o.t.Error(err)
		}
	})
}

func (o *office) pending() (Definition, Firing) {
	o.t.Helper()
	d := o.create(Create{Name: "Script", MemberID: o.member.Member, Action: Action{Bash: "cat"}})
	var f Firing
	o.owner(func(a Access) (err error) {
		f, err = a.Fire(d.ID, Manual{Data: json.RawMessage(`{"body":"$(untrusted)"}`)})
		return err
	})
	return d, f
}

func TestAutomationArchiveDuringAcquisition(t *testing.T) {
	o := dispatchFixture(t)
	d, f := o.pending()
	o.runCommands()
	at, release := faulttest.Block(t, "commands/start/before-claim")
	done := make(chan error, 1)
	go func() { done <- o.execute(t.Context(), f.ID) }()
	select {
	case <-at:
	case err := <-done:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("didn't acquire")
	}
	o.archive(true)
	o.archive(false)
	release()
	must(t, <-done)
	if o.host.Starts() != 0 || o.history(d)[0].Reason != "archived" {
		t.Fatal("script won the race after archive")
	}
}

func TestAutomationDispatchRecovery(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(map[bool]string{false: "rejoin", true: "missing"}[missing], func(t *testing.T) {
			o := dispatchFixture(t)
			d, f := o.pending()
			o.owner(func(a Access) error { _, err := a.Update(d.ID, Patch{Action: &Action{Bash: "edited"}}); return err })
			o.host.check = func(script string, opts link.RunOptions) {
				var doc ScriptInput
				if script != "cat" || !strings.HasSuffix(string(opts.Stdin), "\n") || json.Unmarshal(opts.Stdin, &doc) != nil || doc.RunID != f.RunID() || doc.AutomationID != d.ID || string(doc.Data) != string(f.Data) || doc.Time != f.CreatedAt.Truncate(time.Second) {
					t.Error("wrong script snapshot or input")
				}
			}
			started := make(chan link.CommandID, 1)
			o.host.AfterStart = func(ctx context.Context, key link.CommandID) error { started <- key; return nil }
			o.runCommands()
			// Stop the automation worker after the dispatch commits, before it
			// can persist the result. The command service is independently live.
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- o.execute(ctx, f.ID) }()
			var native link.CommandID
			select {
			case native = <-started:
			case err := <-done:
				t.Fatal(err)
			case <-time.After(5 * time.Second):
				t.Fatal("didn't start")
			}
			cancel()
			if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			var st commands.Status
			o.owner(func(a Access) (err error) {
				if !errors.Is(a.Delete(d.ID), ErrConflict) {
					t.Fatal("deleted active automation")
				}
				if _, err = a.Update(d.ID, Patch{Enabled: new(false)}); err != nil {
					return err
				}
				st, err = o.jobs.Lookup(a.tx, string(f.ID))
				return err
			})
			o.host.Finish(native, 0, "")
			result, err := o.jobs.Wait(t.Context(), st.ID, 5*time.Second)
			must(t, err)
			if !result.Done() {
				t.Fatal("command still running")
			}
			if missing {
				must(t, o.jobs.Forget(t.Context(), st.ID))
			}
			for range 2 {
				must(t, o.execute(t.Context(), f.ID))
			}
			got := o.history(d)[0]
			if o.host.Starts() != 1 || missing && got.Reason != "dispatch_interrupted" || !missing && (got.Status != "succeeded" || got.ExitCode == nil || *got.ExitCode != 0) {
				t.Fatalf("got %s %s after %d starts", got.Status, got.Reason, o.host.Starts())
			}
		})
	}
}

func TestAutomationPathAndExit(t *testing.T) {
	o := dispatchFixture(t)
	const path = `$(whoami)/a 'b`
	d := o.create(Create{Name: "Script", MemberID: o.member.Member, Action: Action{Path: "~/" + path}})
	var f Firing
	o.owner(func(a Access) (err error) { f, err = a.Fire(d.ID, Manual{}); return err })
	o.host.check = func(script string, opts link.RunOptions) {
		if script != `exec /bin/bash -- "$HOME/$AUTOMATION_SCRIPT"` || opts.Env["AUTOMATION_SCRIPT"] != path {
			t.Error("path became shell source")
		}
	}
	o.host.AfterStart = func(ctx context.Context, key link.CommandID) error { o.host.Finish(key, 12, ""); return nil }
	o.runCommands()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	must(t, o.execute(ctx, f.ID))
	must(t, o.execute(ctx, f.ID))
	got := o.history(d)[0]
	if o.host.Starts() != 1 || got.Status != "failed" || got.Reason != "nonzero_exit" {
		t.Fatal("failed script was not settled once")
	}
}

func TestAutomationProvisioning(t *testing.T) {
	o := dispatchFixture(t)
	ms := o.machines
	var waiting id.Machine
	o.owner(func(a Access) error {
		var err error
		waiting, err = ms.Reserve(a.tx, machines.Spec{Size: "small"})
		if err != nil {
			return err
		}
		choice, _, _, err := team.Assignment(a.tx, o.manager.Agent)
		if err != nil {
			return err
		}
		o.member, err = o.people.CreateMember(a.tx, o.manager, team.NewMember{Name: "Pending", Machine: waiting, Choice: choice})
		return err
	})
	d, f := o.pending()
	o.runCommands()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	must(t, o.execute(ctx, f.ID))
	if o.host.Starts() != 0 || o.history(d)[0].Status != "pending" {
		t.Fatal("started before provisioning")
	}
	// Replace the reservation with an existing Host under the same ID.
	o.owner(func(a Access) error {
		if err := ms.Remove(a.tx, waiting); err != nil {
			return err
		}
		return ms.AttachAt(a.tx, waiting, id.New[id.Host]())
	})
	o.host.AfterStart = func(ctx context.Context, key link.CommandID) error { o.host.Finish(key, 0, ""); return nil }
	must(t, o.execute(ctx, f.ID))
	if o.host.Starts() != 1 || o.history(d)[0].Status != "succeeded" {
		t.Fatal("not resumed after provisioning")
	}
	_, failed := o.pending()
	o.owner(func(a Access) error { return ms.Remove(a.tx, waiting) })
	must(t, o.execute(ctx, failed.ID))
	o.owner(func(a Access) error {
		got, _, err := a.Run(failed.AutomationID, failed.RunID())
		if err == nil && got.Reason != "machine_unavailable" {
			t.Fatal("unavailable machine should fail once")
		}
		return err
	})
}

func TestAutomationMismatchedReceipt(t *testing.T) {
	o := dispatchFixture(t)
	d, f := o.pending()
	o.host.AfterStart = func(ctx context.Context, key link.CommandID) error { o.host.Finish(key, 0, ""); return nil }
	o.runCommands()
	// Simulate a stale receipt for the wrong principal and Machine. A valid
	// firing key alone cannot confer trust in the exit result or log path.
	q, err := request(f, o.manager, d.Action)
	must(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err = o.jobs.Start(ctx, q, func(tx *store.Tx) error { return o.claim(tx, f, d.owner) })
	must(t, err)
	must(t, o.execute(ctx, f.ID))
	o.owner(func(a Access) error {
		got, log, err := a.Run(d.ID, f.RunID())
		if err == nil && (got.Reason != "command_mismatch" || log != "" || o.host.Starts() != 1) {
			t.Fatal("wrong command trusted or run again")
		}
		return err
	})
}
