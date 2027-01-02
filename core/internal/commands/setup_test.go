package commands

import (
	"context"
	"crypto/ed25519"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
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

type setupHost struct {
	*linktest.Machine
	machines.Installer
	calls chan link.RunOptions
}

func (setupHost) Release(string) (string, error)         { return "", link.ErrUnavailable }
func (h setupHost) Probe(context.Context, id.Host) error { return nil }
func (h setupHost) Bash(ctx context.Context, script string, opts link.RunOptions) (link.Command, error) {
	cmd, err := h.Machine.Bash(ctx, script, opts)
	h.calls <- opts
	return cmd, err
}

func TestMachineSetupRecoveryAndRetry(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	dir := storetest.Dir(t)
	host := setupHost{Machine: &linktest.Machine{}, calls: make(chan link.RunOptions, 4)}
	var db *store.DB
	var ms *machines.Service
	var jobs *Service
	var m id.Machine
	failed, finished := 0, 0
	var shutdown context.CancelFunc
	open := func() func() {
		life, stop := context.WithCancel(ctx)
		shutdown = stop
		var err error
		db, err = store.Open(life, dir, events.Schema, hosts.Schema, places.Schema, machines.Schema, Schema)
		check(t, err)
		ms = machines.New(db, events.New(), registry{host}, placestest.Config())
		jobs = New(db, ms)
		check(t, ms.Start(life, machines.Handlers{Commands: jobs, Installer: host,
			Failed:   func(*store.Tx, id.Machine, string) error { failed++; return nil },
			Finished: func(*store.Tx, id.Machine) error { finished++; return nil },
			Setup:    func(*store.Tx, id.Machine) (string, error) { return "new", nil },
		}))
		done := make(chan error, 1)
		go func() { done <- jobs.Run(life, Handlers{}) }()
		return func() {
			stop()
			ms.Close()
			if err := receive(t, done); err != nil && !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
			check(t, db.Close())
		}
	}
	closeCore := open()
	enrollment, err := hosts.New(db, dir)
	check(t, err)
	key, _, err := ed25519.GenerateKey(nil)
	check(t, err)
	at, release := faulttest.Block(t, "machines/settle/before-commit")
	defer release()
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		h, err := enrollment.Register(tx, key)
		if err != nil {
			return err
		}
		m, err = ms.Reserve(tx, machines.Spec{Host: h, Project: "project", SetupScript: "old"})
		if err != nil {
			return err
		}
		return ms.Provision(tx, m)
	}))
	first := receive(t, host.calls)
	if string(first.Stdin) != "old" || first.Env["PROJECT_HOSTNAME"] == "" {
		t.Fatal("setup did not receive the script and hostname")
	}
	if _, err := ms.Acquire(ctx, m); !errors.Is(err, problem.Unavailable) {
		t.Fatal("ordinary work during setup", err)
	}
	st, err := ms.Status(ctx, m)
	check(t, err)
	if st.Setup.Command == "" {
		t.Fatal("setup did not bind before launch")
	}
	host.Finish(first.ID, 7, "failed output")
	receive(t, at)
	if err := jobs.Forget(ctx, st.Setup.Command); !errors.Is(err, problem.Conflict) {
		t.Fatal("lost setup receipt", err)
	}
	check(t, jobs.prune(ctx, time.Now().Add(time.Hour)))
	// Lose the settlement transaction, but keep the completed Host command.
	shutdown()
	release()
	closeCore()
	closeCore = open()
	defer closeCore()
	if err := ms.WaitReady(ctx, m); !errors.Is(err, problem.Unavailable) {
		t.Fatal(err)
	}
	if host.Starts() != 1 {
		t.Fatal("reran setup on recovery")
	}
	got, err := ms.SetupLogs(ctx, m)
	check(t, err)
	if got != "failed output" {
		t.Fatal(got)
	}
	check(t, host.ForgetCommand(ctx, first.ID))
	if _, err := ms.SetupLogs(ctx, m); !errors.Is(err, problem.NotFound) || err.Error() != "The setup output is no longer available." {
		t.Fatal("missing Host output", err)
	}
	retry := func(tx *store.Tx) error { return ms.RetrySetup(tx, m, 1, true) }
	check(t, db.Write(ctx, retry))
	second := receive(t, host.calls)
	if string(second.Stdin) != "new" || second.ID == first.ID {
		t.Fatal("old setup reused")
	}
	host.Finish(second.ID, 1, strings.Repeat("x", 16<<20+1))
	if err := ms.WaitReady(ctx, m); !errors.Is(err, problem.Unavailable) {
		t.Fatal(err)
	}
	if _, err := ms.SetupLogs(ctx, m); !errors.Is(err, problem.TooLarge) {
		t.Fatal("truncated large log", err)
	}
	if err := db.Write(ctx, retry); !errors.Is(err, problem.Conflict) {
		t.Fatal("stale attempt", err)
	}
	check(t, db.Write(ctx, func(tx *store.Tx) error { return ms.RetrySetup(tx, m, 2, false) }))
	third := receive(t, host.calls)
	if string(third.Stdin) != "new" {
		t.Fatal("lost saved script")
	}
	host.Finish(third.ID, 0, "ready")
	check(t, ms.WaitReady(ctx, m))
	host.SetOnline(false)
	check(t, db.Write(ctx, func(tx *store.Tx) error { return ms.Provision(tx, m) }))
	if failed != 2 || finished != 1 || host.Starts() != 3 {
		t.Fatal("settlement count", failed, finished, host.Starts())
	}
}
