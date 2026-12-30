package commands

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/protocol"
)

type Spec struct {
	Key     string
	Kind    Kind
	Machine id.Machine
	Agent   id.Agent
	Script  string
	Program string
	Args    []string `json:",omitempty"`
	Cwd     string
	Env     map[string]string `json:",omitempty"`
	Stdin   []byte            `json:",omitempty"`
	Timeout time.Duration
}

type Handlers struct {
	Environment func(context.Context, id.Machine) (map[string]string, error)
	// Deliver saves the input in the transaction that acknowledges it. Return
	// nil for a deleted agent, an error to roll back and retry.
	Deliver func(*store.Tx, Status, Notice) error
	// Activity records a work transition with the agent's dispatch or result.
	Activity func(*store.Tx, Status) error
}

type Service struct {
	db       *store.DB
	machines *machines.Service
	ready    chan struct{}
	stopped  chan struct{}
	ctx      context.Context // Run lifetime. Published with handlers by closing ready.
	handlers Handlers
	launches chan launch
	wake     chan struct{}
	mu       sync.Mutex
	waiters  map[id.Command]chan struct{}
	sending  map[id.Command]context.CancelFunc
}

func New(db *store.DB, ms *machines.Service) *Service {
	return &Service{
		db: db, machines: ms,
		ready: make(chan struct{}), stopped: make(chan struct{}),
		launches: make(chan launch), wake: make(chan struct{}, 1),
		waiters: make(map[id.Command]chan struct{}), sending: make(map[id.Command]context.CancelFunc),
	}
}

func (s *Service) activity(tx *store.Tx, st Status) error {
	if st.Agent != "" && s.handlers.Activity != nil {
		return s.handlers.Activity(tx, st)
	}
	return nil
}

func (q Spec) request() (store.Request, error) {
	req := store.Request{Operation: "commands.start", Key: q.Key}
	if q.Machine == "" || strings.TrimSpace(q.Key) == "" {
		return req, problem.Invalid.Errorf("expected a Machine and request key")
	}
	switch q.Kind {
	case AgentBash, Automation:
		if q.Agent == "" || q.Script == "" {
			return req, problem.Invalid.Errorf("expected an agent and script")
		}
	case Owner, Setup, Startup:
		if q.Agent != "" {
			return req, problem.Invalid.Errorf("unexpected agent")
		}
	default:
		return req, problem.Invalid.Errorf("unknown command kind")
	}
	if q.Kind == Setup && (q.Script == "" || len(q.Stdin) > 0) {
		return req, problem.Invalid.Errorf("setup requires a script and no stdin")
	}
	o := q.options("validate")
	if q.Script != "" {
		if q.Program != "" || len(q.Args) > 0 {
			return req, problem.Invalid.Errorf("choose a script or an executable")
		}
		if err := link.ValidateBash(q.Script, o); err != nil {
			return req, err
		}
	} else if err := link.ValidateExec(q.Program, q.Args, o); err != nil {
		return req, err
	}
	raw, err := json.Marshal(q)
	if err != nil {
		return req, err
	}
	if len(raw) > 24<<20 {
		return req, problem.TooLarge.Errorf("command exceeds 24 MiB")
	}
	if q.Kind == Setup {
		raw = []byte("setup:" + q.Machine)
	}
	req.Digest = sha256.Sum256(raw)
	return req, nil
}

func (q Spec) options(native link.CommandID) link.RunOptions {
	return link.RunOptions{ID: native, Cwd: q.Cwd, Env: q.Env, Stdin: q.Stdin, Timeout: q.Timeout}
}

type launch struct {
	machine         link.Machine
	status          Status
	script, program string
	args            []string
	opts            link.RunOptions
	ack             chan struct{}
}

// Start waits for the first Host acknowledgement, independent of process
// lifetime. A committed dispatch belongs to Core even if the caller leaves.
func (s *Service) Start(ctx context.Context, q Spec, claim func(*store.Tx) error) (Status, error) {
	select {
	case <-s.ready:
	case <-s.stopped:
		return Status{}, store.ErrClosed
	case <-ctx.Done():
		return Status{}, ctx.Err()
	}
	req, err := q.request()
	if err != nil {
		return Status{}, err
	}
	var st Status
	var found bool
	lookup := func(tx *store.Tx) error {
		c, ok, err := store.Replay(tx, req)
		if err != nil || !ok {
			return err
		}
		found = true
		st, err = get(tx, id.Command(c))
		return err
	}
	if err := s.db.Read(ctx, lookup); err != nil || found {
		return st, err
	}
	if q.Agent != "" && claim == nil {
		return Status{}, problem.Invalid.Errorf("agent command requires a claim")
	}
	if q.Kind == AgentBash && s.handlers.Deliver == nil {
		return Status{}, problem.Unavailable.Errorf("Bash delivery unavailable")
	}
	if q.Kind == AgentBash {
		if err := s.machines.WaitReady(ctx, q.Machine); err != nil {
			return Status{}, err
		}
	}
	var lease machines.Lease
	if q.Kind == Setup {
		lease, err = s.machines.AcquireSetup(ctx, q.Machine, q.Key)
	} else if q.Kind == Automation {
		ready, cancel := context.WithTimeout(ctx, 35*time.Second)
		lease, err = s.machines.AcquireReady(ready, q.Machine)
		cancel()
	} else {
		lease, err = s.machines.Acquire(ctx, q.Machine)
	}
	if err != nil {
		return Status{}, err
	}
	defer lease.Release()
	var injected map[string]string
	if s.handlers.Environment != nil {
		injected, err = s.handlers.Environment(ctx, q.Machine)
		if err != nil {
			return Status{}, err
		}
	}
	native := link.CommandID(rand.Text())
	opts := q.options(native)
	opts.Env = make(map[string]string, len(q.Env)+len(injected)+1)
	maps.Copy(opts.Env, q.Env)
	maps.Copy(opts.Env, injected)
	delete(opts.Env, protocol.InvocationEnv)
	if err := opts.Validate(); err != nil {
		return Status{}, err
	}
	fault.Point("commands/start/before-claim")
	ready := lease.Ready()
	err = s.db.Write(ctx, func(tx *store.Tx) error {
		if err := lookup(tx); err != nil || found {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.ctx.Err(); err != nil {
			return err
		}
		if !ready {
			return link.ErrOffline
		}
		if err := lease.HoldCommand(tx); err != nil {
			return err
		}
		if claim != nil {
			if err := claim(tx); err != nil {
				return err
			}
		}
		st = Status{
			ID: id.New[id.Command](), Machine: q.Machine, Kind: q.Kind, Agent: q.Agent,
			SubmittedAt: time.Now().UTC().Truncate(time.Millisecond), Command: link.Command{ID: native, State: Dispatching},
		}
		if q.Kind == Setup {
			if err := s.machines.BindSetup(tx, q.Machine, q.Key, st.ID); err != nil {
				return err
			}
		}
		return s.insert(tx, req, &st)
	})
	if err != nil {
		return Status{}, err
	}
	if found {
		return st, nil
	}
	lease.Release() // the durable hold took over
	fault.Point("commands/start/after-claim")
	if q.Agent != "" {
		opts.Env[protocol.InvocationEnv] = string(st.ID) + "." + string(native)
	}
	opts.Stdin = bytes.Clone(q.Stdin)
	if q.Kind == Setup {
		opts.Stdin = []byte(q.Script)
		q.Script = "exec /bin/bash /dev/fd/3 3<&0 </dev/null"
	}
	job := launch{
		machine: lease.Machine, status: st, script: q.Script, program: q.Program,
		args: slices.Clone(q.Args), opts: opts, ack: make(chan struct{}),
	}
	select {
	case s.launches <- job:
	case <-s.ctx.Done():
		return st, s.ctx.Err()
	}
	select {
	case <-job.ack:
		latest, err := s.read(s.ctx, st.ID)
		if err != nil {
			return st, err
		}
		return latest, nil
	case <-ctx.Done():
		return st, ctx.Err()
	case <-s.ctx.Done():
		return st, s.ctx.Err()
	}
}

// Wait with zero duration polls. Cancellation returns a snapshot, never Stop.
func (s *Service) Wait(ctx context.Context, c id.Command, d time.Duration) (Status, error) {
	if d < 0 {
		return Status{}, problem.Invalid.Errorf("negative wait")
	}
	if d == 0 {
		return s.read(ctx, c)
	}
	// Subscribe before looking so completion cannot fall into a gap.
	s.mu.Lock()
	done := s.waiters[c]
	if done == nil {
		done = make(chan struct{})
		s.waiters[c] = done
	}
	s.mu.Unlock()
	st, err := s.read(context.WithoutCancel(ctx), c)
	if err != nil || st.Done() {
		if err == nil || errors.Is(err, problem.NotFound) {
			s.finished(c)
		}
		return st, err
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	case <-s.stopped:
		return st, store.ErrClosed
	case <-ctx.Done():
		err = ctx.Err()
	}
	latest, readErr := s.read(context.WithoutCancel(ctx), c)
	if readErr != nil {
		return st, readErr
	}
	return latest, err
}

func (s *Service) finished(c id.Command) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cancel := s.sending[c]; cancel != nil {
		cancel()
	}
	if done := s.waiters[c]; done != nil {
		delete(s.waiters, c)
		close(done)
	}
}

// Stop persists intent first. Observation retries it across disconnects.
func (s *Service) Stop(ctx context.Context, c id.Command) error {
	var st Status
	err := s.db.Write(ctx, func(tx *store.Tx) error {
		var err error
		st, err = get(tx, c)
		if err != nil || st.Done() || st.StopRequested {
			return err
		}
		_, err = tx.Exec(`UPDATE commands SET stopping=1 WHERE id=?`, c)
		return err
	})
	if err != nil || st.Done() {
		return err
	}
	if m, err := s.machines.CommandHost(ctx, st.Machine); err == nil {
		requestStop(ctx, m, st.Command.ID)
	}
	return nil
}

func (s *Service) OpenOutput(ctx context.Context, id id.Command, opts link.OutputOptions) (io.ReadCloser, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	st, err := s.Wait(ctx, id, 0)
	if err != nil {
		return nil, err
	}
	return s.openSnapshot(ctx, st, opts)
}

// OpenRuntimeOutput binds the read to the previously authorized Host
// command, even if the logical ID was forgotten and reused meanwhile.
func (s *Service) OpenRuntimeOutput(ctx context.Context, st Status, opts link.OutputOptions) (io.ReadCloser, error) {
	if st.Agent == "" || opts.Follow || opts.Validate() != nil {
		return nil, link.ErrInvalid
	}
	current, err := s.Wait(ctx, st.ID, 0)
	if err != nil || current.Machine != st.Machine || current.Command.ID != st.Command.ID || current.Agent != st.Agent || current.Kind != st.Kind {
		return nil, link.ErrNotFound
	}
	return s.openSnapshot(ctx, st, opts)
}

func (s *Service) outputLease(ctx context.Context, st Status) (machines.Lease, error) {
	if st.Kind == Setup {
		return s.machines.AcquireSetupOutput(ctx, st.Machine)
	}
	return s.machines.Acquire(ctx, st.Machine)
}

func (s *Service) openSnapshot(ctx context.Context, st Status, opts link.OutputOptions) (io.ReadCloser, error) {
	if st.Command.State == Failed {
		return nil, link.ErrNotFound
	}
	lease, err := s.outputLease(ctx, st)
	if err != nil {
		return nil, err
	}
	reader, err := lease.Machine.OpenOutput(ctx, st.Command.ID, opts)
	if err != nil {
		lease.Release()
		return nil, err
	}
	return heldReader{reader, lease.Release}, nil
}

type heldReader struct {
	io.ReadCloser
	release func()
}

func (r heldReader) Close() error {
	defer r.release()
	return r.ReadCloser.Close()
}

// Forget removes the Host copy first. A failed launch or missing Host
// record needs no cleanup. Unconsumed deliveries must survive deletion.
func (s *Service) Forget(ctx context.Context, c id.Command) error {
	st, err := s.read(ctx, c)
	if errors.Is(err, problem.NotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if st.Kind == Setup {
		err := s.db.Read(ctx, func(tx *store.Tx) error {
			pending, err := s.machines.PendingSetup(tx, c)
			if err != nil {
				return err
			}
			if pending {
				return problem.Conflict.Errorf("setup not settled")
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if !st.removable() {
		return problem.Conflict.Errorf("command still in use")
	}
	if st.Command.State != Failed {
		lease, err := s.outputLease(ctx, st)
		if err == nil {
			defer lease.Release()
			err = lease.Machine.ForgetCommand(ctx, st.Command.ID)
		}
		if err != nil && !errors.Is(err, link.ErrNotFound) && !errors.Is(err, problem.NotFound) {
			return err
		}
	}
	return s.db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM commands WHERE id=?`, c)
		return err
	})
}
