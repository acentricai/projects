package network

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/linktest"
	"github.com/acentricai/projects/internal/link/netstream"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type registry struct {
	hosts map[id.Host]*endpoint
	calls atomic.Int32
}

func (r *registry) Ready(id.Host) (int64, bool)             { return 1, true }
func (r *registry) Machine(h id.Host) (link.Machine, error) { r.calls.Add(1); return r.hosts[h], nil }

type endpoint struct {
	*linktest.Machine
	id      id.Host
	machine id.Machine
	dial    func(context.Context) (net.Conn, error)
}

func (e *endpoint) DialLoopback(ctx context.Context, _ uint16) (net.Conn, error) { return e.dial(ctx) }

type lab struct {
	*Service
	registry   *registry
	enrollment *hosts.Service
}

func newLab(t *testing.T) *lab {
	t.Helper()
	db := storetest.Open(t, events.Schema, hosts.Schema, places.Schema, machines.Schema, commands.Schema, Schema)
	enrollment, err := hosts.New(db, storetest.Dir(t))
	check(t, err)
	reg := &registry{hosts: map[id.Host]*endpoint{}}
	ms := machines.New(db, events.New(), reg, placestest.Config())
	jobs := commands.New(db, ms)
	return &lab{New(db, ms, jobs), reg, enrollment}
}

func (l *lab) add(t *testing.T, project id.Project) *endpoint {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(nil)
	check(t, err)
	e := &endpoint{Machine: &linktest.Machine{}}
	check(t, l.db.Write(t.Context(), func(tx *store.Tx) error {
		var err error
		e.id, err = l.enrollment.Register(tx, pub)
		if err != nil {
			return err
		}
		e.machine, err = l.machines.Attach(tx, e.id)
		if err != nil {
			return err
		}
		return l.machines.Assign(tx, e.machine, project)
	}))
	l.registry.hosts[e.id] = e
	return e
}

// A dial may return successfully even if its grant has been changed in
// the meantime. Restoring the identical script cannot authorize that dial.
func TestReplaceDuringDial(t *testing.T) {
	l := newLab(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	project := id.New[id.Project]()
	src, dst := l.add(t, project), l.add(t, project)
	start := make(chan struct{})
	dst.dial = func(ctx context.Context) (net.Conn, error) {
		close(start)
		<-ctx.Done()
		a, b := net.Pipe()
		b.Close()
		return a, nil
	}
	p := Port{8080, "/start"}
	name, err := l.Expose(ctx, dst.id, p)
	check(t, err)
	dir, err := os.MkdirTemp("/tmp", "network-") // short Unix socket on macOS
	check(t, err)
	defer os.RemoveAll(dir)
	path := dir + "/proxy"
	ln, err := net.Listen("unix", path)
	check(t, err)
	done := make(chan error, 1)
	go func() { done <- l.Serve(ctx, src.id, ln) }()
	if _, err := netstream.Dial(ctx, path, name+":8081"); err == nil || l.registry.calls.Load() != 0 {
		t.Fatal("unexposed port reached Machine")
	}
	result := make(chan error, 1)
	go func() {
		c, err := netstream.Dial(ctx, path, name+":8080")
		if c != nil {
			c.Close()
		}
		result <- err
	}()
	select {
	case <-start:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	_, err = l.Expose(ctx, dst.id, Port{Number: 8080})
	check(t, err)
	_, err = l.Expose(ctx, dst.id, p)
	check(t, err)
	if err := <-result; err == nil || ctx.Err() != nil {
		t.Fatalf("stale caller was not interrupted: %v", err)
	}
	ln.Close()
	<-done
	check(t, l.db.Write(ctx, func(tx *store.Tx) error {
		if err := l.machines.Unassign(tx, dst.machine, project); err != nil {
			return err
		}
		if err := Release(tx, dst.machine); err != nil {
			return err
		}
		return l.machines.Assign(tx, dst.machine, id.New[id.Project]())
	}))
	list, err := l.List(ctx, dst.id)
	check(t, err)
	if list.Hostname == name || len(list.Ports) > 0 {
		t.Fatal("borrowed Machine retained its previous exposures")
	}
}

func TestStartupReceipts(t *testing.T) {
	l := newLab(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	project := id.New[id.Project]()
	src, dst := l.add(t, project), l.add(t, project)
	for _, ep := range []*endpoint{src, dst} {
		ep.AfterStart = func(_ context.Context, c link.CommandID) error { ep.Finish(c, 1, "failed"); return nil }
	}
	done := make(chan error, 1)
	go func() { done <- l.jobs.Run(ctx, commands.Handlers{}) }()
	defer func() {
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	name, err := l.Expose(ctx, dst.id, Port{8080, "/start"})
	check(t, err)
	r, g, err := l.join(ctx, src.id, name, 8080)
	check(t, err)
	defer l.leave(r.generation, g)
	_, err = l.jobs.Start(ctx, commands.Spec{Key: "other", Kind: commands.Startup, Machine: src.machine, Program: "/bin/bash"}, nil)
	check(t, err)
	setKey := func(key string) {
		check(t, l.db.Write(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE exposures SET startup_key=? WHERE generation=?`, key, r.generation)
			return err
		}))
	}
	setKey("other")
	if err := l.ensure(ctx, r); !errors.Is(err, link.ErrConflict) {
		t.Fatalf("accepted receipt from another Machine: %v", err)
	}
	setKey("forgotten")
	if err := l.ensure(ctx, r); !errors.Is(err, link.ErrUnavailable) || dst.Starts() != 1 {
		t.Fatalf("did not replace a missing receipt: %v", err)
	}
	// A new Service has no in-memory gates or cooldowns.
	recovered := New(l.db, l.machines, l.jobs)
	if err := recovered.ensure(ctx, r); !errors.Is(err, coolingDown) || dst.Starts() != 1 {
		t.Fatalf("retried a recent failure: %v", err)
	}
}
