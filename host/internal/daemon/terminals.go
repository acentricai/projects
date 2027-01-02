//go:build darwin || linux

package daemon

import (
	"context"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"sync"
	"time"

	machines "github.com/acentricai/projects/internal/link"
)

var _ machines.Terminals = (*Daemon)(nil)

// Sessions belong to one running daemon, independently of its command state.
type terminalSet struct {
	mu   sync.Mutex
	byID map[machines.TerminalID]*session
}

type session struct {
	cmd    *exec.Cmd
	master *os.File
	stop   chan struct{}
	done   chan struct{}

	// When both locks are needed, take terminalSet.mu before mu.
	mu       sync.Mutex
	ready    *sync.Cond
	info     machines.TerminalInfo
	current  *attachment
	scroll   scrollBuffer
	stopping bool
	exited   bool
	code     int
	writeMu  sync.Mutex
}

// leader names the live terminal whose shell is process pid.
func (ts *terminalSet) leader(pid int) machines.TerminalID {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	for id, s := range ts.byID {
		s.mu.Lock()
		found := !s.exited && s.cmd.Process != nil && s.cmd.Process.Pid == pid
		s.mu.Unlock()
		if found {
			return id
		}
	}
	return ""
}

func (d *Daemon) ListTerminals(ctx context.Context) ([]machines.TerminalInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ts := &d.terminals
	ts.mu.Lock()
	defer ts.mu.Unlock()
	list := make([]machines.TerminalInfo, 0, len(ts.byID))
	for _, s := range ts.byID {
		s.mu.Lock()
		list = append(list, s.info)
		s.mu.Unlock()
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	return list, nil
}

func (d *Daemon) OpenTerminal(ctx context.Context, opts machines.TerminalOptions) (machines.Terminal, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	if opts.Cwd == "" {
		opts.Cwd = d.folder
	}
	if opts.Cwd == "" {
		opts.Cwd = "~"
	}
	cwd, err := machinePath(ctx, opts.Cwd)
	if err != nil {
		return nil, err
	}
	var cmd *exec.Cmd
	if opts.Command == "" {
		shell := os.Getenv("SHELL")
		if shell == "" {
			shell = "/bin/bash"
		}
		cmd = exec.Command(shell, "-l")
	} else {
		cmd = exec.Command("/bin/bash", "-c", opts.Command)
	}
	cmd.Dir = cwd
	cmd.Env = append(cmd.Environ(), "TERM=xterm-256color")
	for k, v := range opts.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}

	ts := &d.terminals
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.closed.Load() {
		return nil, machines.ErrOffline
	}
	var hold *os.File
	if d.folder != "" {
		hold, err = Activity(filepath.Dir(d.root), false)
		if err != nil {
			return nil, machines.ErrOffline
		}
	}
	size := opts.InitialSize()
	master, err := startPTY(cmd, size)
	if err != nil {
		if hold != nil {
			hold.Close()
		}
		return nil, fileError(err)
	}
	id := machines.TerminalID(rand.Text())
	s := &session{
		cmd: cmd, master: master, stop: make(chan struct{}), done: make(chan struct{}),
		info: machines.TerminalInfo{ID: id, Cwd: cwd, Size: size, StartedAt: time.Now()},
	}
	s.ready = sync.NewCond(&s.mu)
	if ts.byID == nil {
		ts.byID = make(map[machines.TerminalID]*session)
	}
	ts.byID[id] = s
	a := s.attach()
	go func() {
		if hold != nil {
			defer hold.Close()
		}
		ts.run(s)
	}()
	return a, nil
}

func (ts *terminalSet) lookup(ctx context.Context, id machines.TerminalID) (*session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := id.Validate(); err != nil {
		return nil, err
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	s := ts.byID[id]
	if s == nil {
		return nil, machines.ErrNotFound
	}
	return s, nil
}

func (d *Daemon) AttachTerminal(ctx context.Context, id machines.TerminalID) (machines.Terminal, error) {
	s, err := d.terminals.lookup(ctx, id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.exited || s.stopping {
		return nil, machines.ErrNotFound
	}
	return s.attach(), nil
}

// CloseTerminal requests termination even if the caller stops waiting.
func (d *Daemon) CloseTerminal(ctx context.Context, id machines.TerminalID) error {
	s, err := d.terminals.lookup(ctx, id)
	if err != nil {
		return err
	}
	s.shutdown()
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *session) shutdown() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stopping && !s.exited {
		s.stopping = true
		close(s.stop)
	}
}

func (ts *terminalSet) run(s *session) {
	drained := make(chan struct{})
	go func() {
		s.readOutput()
		close(drained)
	}()
	waited := make(chan struct{})
	go func() {
		_ = s.cmd.Wait()
		close(waited)
	}()
	select {
	case <-s.stop:
		s.hangup()
		<-waited
	case <-waited:
	}

	// Drain the last bytes, even for commands that exit immediately. A
	// background child may still have the slave open after its parent exits.
	select {
	case <-drained:
	case <-time.After(200 * time.Millisecond):
	}
	s.mu.Lock()
	s.stopping = true
	s.master.Close()
	s.mu.Unlock()
	<-drained

	ts.mu.Lock()
	defer ts.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(ts.byID, s.info.ID)
	s.code = exitCode(s.cmd.ProcessState)
	s.info.Attached = false
	s.exited = true
	s.ready.Broadcast()
	close(s.done)
}
