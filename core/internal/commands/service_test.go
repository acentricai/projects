package commands

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	"github.com/acentricai/projects/internal/link/protocol"
)

type registry struct{ host link.Machine }

func (r registry) Ready(id.Host) (int64, bool)           { return 1, true }
func (r registry) Machine(id.Host) (link.Machine, error) { return r.host, nil }

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
	}
	panic("unreachable")
}

func allow(*store.Tx) error { return nil }

type fixture struct {
	dir    string
	host   link.Machine
	m      id.Machine
	db     *store.DB
	s      *Service
	cancel context.CancelFunc
	stop   func()
}

func open(t *testing.T, host link.Machine, h Handlers) *fixture {
	t.Helper()
	f := &fixture{dir: storetest.Dir(t), host: host}
	f.start(t, h)
	return f
}

func (f *fixture) start(t *testing.T, h Handlers) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	f.cancel = cancel
	db, err := store.Open(ctx, f.dir, events.Schema, places.Schema, machines.Schema, Schema)
	check(t, err)
	f.db = db
	ms := machines.New(db, events.New(), registry{f.host}, placestest.Config())
	if f.m == "" {
		check(t, db.Write(ctx, func(tx *store.Tx) error { var err error; f.m, err = ms.Attach(tx, "h"); return err }))
	}
	s := New(db, ms)
	f.s = s
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, h) }()
	select {
	case <-s.ready:
	case err := <-done:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("not ready")
	}
	f.stop = sync.OnceFunc(func() {
		cancel()
		if err := receive(t, done); err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(f.stop)
}

func (f *fixture) wait(t *testing.T, c id.Command) Status {
	t.Helper()
	st, err := f.s.Wait(t.Context(), c, 8*time.Second)
	check(t, err)
	if !st.Done() {
		t.Fatal("not finished", st)
	}
	return st
}

func TestConcurrentRetriesAndCancellation(t *testing.T) {
	ctx := t.Context()
	entered, finish := make(chan struct{}), make(chan struct{})
	host := &linktest.Machine{}
	host.BeforeStart = func(ctx context.Context, _ link.CommandID) error {
		close(entered)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-finish:
			return nil
		}
	}
	host.AfterStart = func(ctx context.Context, c link.CommandID) error { host.Finish(c, 7, "original"); return nil }
	f := open(t, host, Handlers{})
	q := Spec{Key: "task", Kind: Owner, Machine: f.m, Script: "cat", Stdin: []byte("original"), Env: map[string]string{"KEY": "value"}}
	call, cancel := context.WithCancel(ctx)
	defer cancel()
	started := make(chan Status, 1)
	go func() {
		st, err := f.s.Start(call, q, nil)
		if !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
		started <- st
	}()
	receive(t, entered)
	cancel()
	st := receive(t, started)
	if st.ID == "" || st.Command.State != Dispatching {
		t.Fatal(st)
	}
	q.Stdin[0] = 'z'
	if _, err := f.s.Start(ctx, q, nil); !errors.Is(err, problem.Conflict) {
		t.Fatal(err)
	}
	q.Stdin = []byte("original")
	if st, err := f.s.Wait(call, st.ID, time.Minute); !errors.Is(err, context.Canceled) || st.StopRequested {
		t.Fatal(st, err)
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			again, err := f.s.Start(ctx, q, nil)
			if err != nil || again.ID != st.ID {
				t.Error(err)
				return
			}
			done, err := f.s.Wait(ctx, st.ID, 4*time.Second)
			if err != nil || !done.Done() || string(done.Command.Result.Tail) != "original" {
				t.Error(err)
				return
			}
			done.Command.Result.Tail[0] = 'x'
			*done.Command.Result.ExitCode = 999
		})
	}
	close(finish)
	wg.Wait()
	f.stop()
	f.start(t, Handlers{})
	done, err := f.s.Start(ctx, q, nil)
	check(t, err)
	if *done.Command.Result.ExitCode != 7 || string(done.Command.Result.Tail) != "original" || host.Starts() != 1 {
		t.Fatal(done)
	}
	host.SetOnline(false)
	if err := f.s.Forget(ctx, st.ID); !errors.Is(err, link.ErrOffline) {
		t.Fatal(err)
	}
	if list, err := f.s.List(ctx, f.m); err != nil || len(list) != 1 {
		t.Fatal(err)
	}
	check(t, f.s.prune(ctx, time.Now().Add(time.Hour)))
	if _, err := f.s.Start(ctx, q, nil); !errors.Is(err, problem.NotFound) {
		t.Fatal("expired key dispatched", err)
	}
}

// Both callers passed the initial key lookup before either can claim.
func TestConcurrentClaims(t *testing.T) {
	ctx := t.Context()
	host := &linktest.Machine{}
	barrier := make(chan struct{}, 2)
	release := make(chan struct{})
	f := open(t, host, Handlers{Environment: func(context.Context, id.Machine) (map[string]string, error) {
		barrier <- struct{}{}
		<-release
		return nil, nil
	}})
	q := Spec{Key: "same", Kind: Owner, Machine: f.m, Script: "true"}
	var claims int
	started := make(chan Status, 2)
	for range 2 {
		go func() {
			st, err := f.s.Start(ctx, q, func(*store.Tx) error { claims++; return nil })
			if err != nil {
				t.Error(err)
			}
			started <- st
		}()
	}
	receive(t, barrier)
	receive(t, barrier)
	close(release)
	one, two := receive(t, started), receive(t, started)
	if one.ID != two.ID || one.ID == "" || host.Starts() != 1 || claims != 1 {
		t.Fatal(one, two, claims)
	}
	remove := func(tx *store.Tx) error { return f.s.machines.Remove(tx, f.m) }
	if err := f.db.Write(ctx, remove); !errors.Is(err, problem.Conflict) {
		t.Fatal(err)
	}
	host.Finish(one.Command.ID, 0, "content")
	f.wait(t, one.ID)
	r, err := f.s.OpenOutput(ctx, one.ID, link.OutputOptions{Offset: 2})
	check(t, err)
	if err := f.db.Write(ctx, remove); !errors.Is(err, problem.Conflict) {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r)
	check(t, err)
	check(t, r.Close())
	if string(b) != "ntent" {
		t.Fatal(string(b))
	}
	check(t, f.db.Write(ctx, remove))
	q.Key = "next"
	if _, err := f.s.Start(ctx, q, nil); !errors.Is(err, problem.NotFound) {
		t.Fatal(err)
	}
}

type checkedHost struct {
	*linktest.Machine
	check func(string, link.RunOptions)
}

func (h checkedHost) Bash(ctx context.Context, script string, o link.RunOptions) (link.Command, error) {
	h.check(script, o)
	return h.Machine.Bash(ctx, script, o)
}

func TestDispatchEnvironmentAndAutomationIdentity(t *testing.T) {
	ctx := t.Context()
	host := &linktest.Machine{}
	var f *fixture
	var resolved atomic.Int32
	var invocation string
	captured := checkedHost{host, func(script string, o link.RunOptions) {
		if o.Env["LOCAL"] != "kept-value" || o.Env["ADDED"] != "injected-value" {
			t.Error("bad environment")
		}
		key := o.Env[protocol.InvocationEnv]
		if script == "private-script" {
			invocation = key
			if err := f.db.Read(ctx, func(tx *store.Tx) error {
				m, a, err := f.s.Caller(tx, key)
				if m != f.m || a != "agent" {
					t.Error("missing live identity")
				}
				return err
			}); err != nil {
				t.Error(err)
			}
		} else if key != "" {
			t.Error("non-agent received a tool identity")
		}
	}}
	f = open(t, captured, Handlers{Environment: func(context.Context, id.Machine) (map[string]string, error) {
		resolved.Add(1)
		return map[string]string{"ADDED": "injected-value", protocol.InvocationEnv: "forged"}, nil
	}})
	q := Spec{Key: "fire", Agent: "agent", Kind: Automation, Machine: f.m, Script: "private-script", Env: map[string]string{"ADDED": "caller-value", "LOCAL": "kept-value", protocol.InvocationEnv: "fake"}, Stdin: []byte("private-stdin")}
	if _, err := f.s.Start(ctx, q, func(*store.Tx) error { return problem.Denied }); !errors.Is(err, problem.Denied) || host.Starts() != 0 {
		t.Fatal(err)
	}
	st, err := f.s.Start(ctx, q, allow)
	check(t, err)
	_, err = f.s.Start(ctx, q, nil)
	check(t, err)
	if resolved.Load() != 2 || q.Env["ADDED"] != "caller-value" {
		t.Fatal("retry resolved environment or mutated caller")
	}
	host.Finish(st.Command.ID, 0, "")
	f.wait(t, st.ID)
	check(t, f.db.Read(ctx, func(tx *store.Tx) error {
		if _, _, err := f.s.Caller(tx, invocation); err == nil {
			t.Fatal("stale identity")
		}
		rows, err := tx.Query(`SELECT * FROM commands`)
		if err != nil {
			return err
		}
		defer rows.Close()
		cols, err := rows.Columns()
		if err != nil {
			return err
		}
		for rows.Next() {
			values := make([]string, len(cols))
			dest := make([]any, len(cols))
			for i := range dest {
				dest[i] = &values[i]
			}
			if err := rows.Scan(dest...); err != nil {
				return err
			}
			for _, secret := range []string{q.Script, "private-stdin", "kept-value", "injected-value", "caller-value"} {
				if strings.Contains(strings.Join(values, " "), secret) {
					t.Error("retained command input")
				}
			}
		}
		return rows.Err()
	}))
	q.Kind, q.Agent, q.Key, q.Script, q.Stdin = Setup, "", "setup", "a", nil
	first, err := f.s.Start(ctx, q, nil)
	check(t, err)
	q.Script = "different"
	second, err := f.s.Start(ctx, q, nil)
	check(t, err)
	if first.ID != second.ID {
		t.Fatal("new setup after upgrade")
	}
}

func TestRequestValidation(t *testing.T) {
	for _, q := range []Spec{{}, {Script: "true", Args: []string{"x"}}, {Script: "true", Program: "sh"}, {Script: "true", Timeout: -1}, {Script: "true", Cwd: "relative"}, {Program: "ls", Env: map[string]string{"BAD=": "env"}}, {Script: "true", Agent: "forged"}} {
		q.Machine, q.Key, q.Kind = "m", "key", Owner
		if _, err := q.request(); err == nil {
			t.Fatalf("invalid command accepted: %+v", q)
		}
	}
}
