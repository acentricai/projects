// Package linktest is a fake Machine for tests. It keeps commands the way a Host
// does, but runs nothing: the test decides how each command ends.
package linktest

import (
	"bytes"
	"context"
	"io"
	"reflect"
	"sync"
	"time"

	"github.com/acentricai/projects/internal/link"
)

// Machine is online and accepts every command until told otherwise.
type Machine struct {
	link.Machine // Nil, so calling a method the fake does not have panics.

	// BeforeStart runs before a new command is recorded. An error refuses it.
	BeforeStart func(context.Context, link.CommandID) error
	// AfterStart runs once it is recorded. An error loses the reply.
	AfterStart func(context.Context, link.CommandID) error

	mu       sync.Mutex
	offline  bool
	starts   int
	commands map[link.CommandID]*command
}

type command struct {
	request any
	state   link.Command
	output  []byte
	done    chan struct{}
}

type request struct {
	program string
	args    []string
	opts    link.RunOptions
}

func (m *Machine) Info() link.Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	return link.Info{ID: "fake", Hostname: "fake", User: "user", Home: "/home/user", OS: "linux", Arch: "amd64", Online: !m.offline}
}

// SetOnline connects or disconnects the Machine. Its commands keep running.
func (m *Machine) SetOnline(online bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.offline = !online
}

// Starts returns how many commands were really started.
func (m *Machine) Starts() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.starts
}

// Finish ends a running command.
func (m *Machine) Finish(id link.CommandID, exit int, output string) {
	m.end(id, link.Exited, link.CommandResult{ExitCode: &exit}, output)
}

func (m *Machine) end(id link.CommandID, state link.CommandState, r link.CommandResult, output string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.commands[id]
	if c == nil || c.state.State.Done() {
		return
	}
	c.output = []byte(output)
	r.Bytes, r.Lines = int64(len(output)), int64(bytes.Count(c.output, []byte("\n")))
	r.Tail = c.output[max(0, len(output)-link.MaxTailBytes):]
	c.state.State, c.state.Result = state, &r
	close(c.done)
}

func (m *Machine) Bash(ctx context.Context, script string, opts link.RunOptions) (link.Command, error) {
	if err := link.ValidateBash(script, opts); err != nil {
		return link.Command{}, err
	}
	return m.start(ctx, request{program: script}, opts)
}

func (m *Machine) Exec(ctx context.Context, program string, args []string, opts link.RunOptions) (link.Command, error) {
	if err := link.ValidateExec(program, args, opts); err != nil {
		return link.Command{}, err
	}
	return m.start(ctx, request{program: program, args: append([]string{}, args...)}, opts)
}

func (m *Machine) start(ctx context.Context, r request, opts link.RunOptions) (link.Command, error) {
	wait := opts.Wait
	opts.Wait = 0
	opts.Stdin = bytes.Clone(opts.Stdin)
	r.opts = opts
	if _, err := m.find(opts.ID); err == link.ErrOffline {
		return link.Command{}, err
	} else if err != nil && m.BeforeStart != nil {
		if err := m.BeforeStart(ctx, opts.ID); err != nil {
			return link.Command{}, err
		}
	}
	m.mu.Lock()
	c, known := m.commands[opts.ID]
	if !known {
		c = &command{request: r, state: link.Command{ID: opts.ID, State: link.Running}, done: make(chan struct{})}
		if m.commands == nil {
			m.commands = map[link.CommandID]*command{}
		}
		m.commands[opts.ID] = c
		m.starts++
	}
	m.mu.Unlock()
	if !reflect.DeepEqual(c.request, r) {
		return link.Command{}, link.ErrConflict
	}
	if !known && m.AfterStart != nil {
		if err := m.AfterStart(ctx, opts.ID); err != nil {
			return link.Command{}, err
		}
	}
	return m.WaitCommand(ctx, opts.ID, wait)
}

func (m *Machine) find(id link.CommandID) (*command, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.offline {
		return nil, link.ErrOffline
	}
	if c := m.commands[id]; c != nil {
		return c, nil
	}
	return nil, link.ErrNotFound
}

func (m *Machine) WaitCommand(ctx context.Context, id link.CommandID, wait time.Duration) (link.Command, error) {
	c, err := m.find(id)
	if err != nil {
		return link.Command{}, err
	}
	if wait > 0 {
		select {
		case <-c.done:
		case <-time.After(wait):
		case <-ctx.Done():
			return link.Command{}, ctx.Err()
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.offline {
		return link.Command{}, link.ErrOffline
	}
	return c.state, nil
}

func (m *Machine) StopCommand(_ context.Context, id link.CommandID) error {
	if _, err := m.find(id); err != nil {
		return err
	}
	m.end(id, link.Stopped, link.CommandResult{StoppedBy: link.StopRequested}, "")
	return nil
}

func (m *Machine) ForgetCommand(_ context.Context, id link.CommandID) error {
	c, err := m.find(id)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !c.state.State.Done() {
		return link.ErrConflict
	}
	delete(m.commands, id)
	return nil
}

// OpenOutput returns the output given to Finish, whatever the stream is.
func (m *Machine) OpenOutput(ctx context.Context, id link.CommandID, o link.OutputOptions) (io.ReadCloser, error) {
	c, err := m.find(id)
	if err != nil {
		return nil, err
	}
	if o.Follow {
		select {
		case <-c.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return io.NopCloser(bytes.NewReader(c.output[min(o.Offset, int64(len(c.output))):])), nil
}
