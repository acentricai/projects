package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/acentricai/projects/internal/launcher"
)

// Each child has its own private stdin pipe. Even SIGKILL of the launcher
// closes both, which means upgrade, not quit. Never signal a process group.
type child struct {
	process *os.Process
	pipe    io.WriteCloser
	done    chan struct{}
}

func start(dir, root, name string, args ...string) (*child, error) {
	log, err := os.OpenFile(filepath.Join(root, "logs", name+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	defer log.Close()
	cmd := exec.Command(filepath.Join(dir, name), args...)
	cmd.Dir = root
	cmd.Stdout = log
	cmd.Stderr = log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		pipe.Close()
		return nil, err
	}
	c := &child{cmd.Process, pipe, make(chan struct{})}
	go func() { _ = cmd.Wait(); close(c.done) }()
	return c, nil
}

func (c *child) exited() <-chan struct{} {
	if c == nil {
		return nil
	}
	return c.done
}
func (c *child) end() {
	if c == nil {
		return
	}
	c.pipe.Close()
	select {
	case <-c.done:
	case <-time.After(30 * time.Second):
		_ = c.process.Kill()
		<-c.done
	}
}

type pair struct{ core, host *child }

func (p *pair) close() { p.core.end(); p.host.end(); *p = pair{} }

// A predecessor may still be closing after a launcher crash. Each process
// takes an exclusive lock in its own state directory before serving.
func ready(ctx context.Context, slot **child, run func() (*child, error), probe func() error) error {
	deadline := time.Now().Add(10 * time.Second)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if *slot == nil {
			// Don't mistake the previous launcher's child for our own.
			if probe() == nil {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(100 * time.Millisecond):
					continue
				}
			}
			c, err := run()
			if err != nil {
				return err
			}
			*slot = c
		}
		if probe() == nil {
			select {
			case <-(*slot).done:
			default:
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-(*slot).done:
			*slot = nil
			if time.Now().After(deadline) {
				return errors.New("program ended before it was ready")
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (p *pair) connect(ctx context.Context, s *service, dir string) (status connectionState, err error) {
	err = ready(ctx, &p.host, func() (*child, error) {
		return start(dir, s.root, "host", "connection", "-stop-with-parent", "-state", filepath.Join(s.root, "connection"))
	}, func() error {
		var e error
		status, e = s.connection(ctx, "status", launcher.Core{})
		return e
	})
	if err == nil && (len(status.PublicKey) != ed25519.PublicKeySize || status.Address == "") {
		err = errors.New("invalid connection identity")
	}
	return status, err
}

func (p *pair) boot(ctx context.Context, s *service, dir, listen string) (launcher.State, error) {
	status, err := p.connect(ctx, s, dir)
	if err != nil {
		return launcher.State{}, err
	}
	list, err := s.connection(ctx, "list", launcher.Core{})
	if err != nil {
		return launcher.State{}, err
	}
	view := launcher.State{Cores: list.Cores, Address: "http://" + listen}
	err = ready(ctx, &p.core, func() (*child, error) {
		return start(dir, s.root, "core", "-stop-with-parent", "-state", filepath.Join(s.root, "core"),
			"-listen", listen, "-origin", view.Address, "-web", filepath.Join(dir, "web"), "-releases", filepath.Join(s.root, "versions"),
			"-connection", "ws://"+status.Address, "-connection-key", base64.StdEncoding.EncodeToString(status.PublicKey))
	}, func() error { return s.operator(ctx, "GET", "/v1/hosts/key", &view) })
	if err == nil && len(view.PublicKey) != ed25519.PublicKeySize {
		err = errors.New("invalid Core identity")
	}
	return view, err
}

func (p *pair) quit(ctx context.Context, s *service, dir string) error {
	p.core.end()
	p.core = nil
	// A previous launcher may have died partway through Stop. Reopen just the
	// connection in that case, so quit reaches all durable commands.
	if _, err := p.connect(ctx, s, dir); err != nil {
		return err
	}
	_, err := s.connection(ctx, "quit", launcher.Core{})
	p.host.end()
	p.host = nil
	return err
}

func (s *service) supervise(ctx context.Context) {
	var p pair
	defer p.close()
	for ctx.Err() == nil {
		s.mu.Lock()
		phase, version, listen := s.state.Phase, s.state.Version, s.config.Listen
		s.mu.Unlock()
		if phase == launcher.Starting || phase == launcher.Stopping {
			dir := filepath.Join(s.root, "versions", version)
			attempt, cancel := context.WithTimeout(ctx, time.Minute)
			var view launcher.State
			var err error
			if phase == launcher.Starting {
				view, err = p.boot(attempt, s, dir, listen)
			} else {
				err = p.quit(attempt, s, dir)
			}
			cancel()
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				p.close()
			}
			s.finish(phase, view, err)
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
			continue
		case <-p.core.exited():
			p.core = nil
		case <-p.host.exited():
			p.host = nil
			p.core.end()
			p.core = nil
		}
		s.mu.Lock()
		if s.state.Phase == launcher.Running {
			s.state.Phase = launcher.Starting
			s.state.Address = ""
			s.notify()
		}
		s.mu.Unlock()
	}
}

func (s *service) finish(phase launcher.Phase, view launcher.State, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Phase != phase { // Stop during startup.
		return
	}
	if phase == launcher.Stopping && err == nil {
		c := s.config
		c.Want = launcher.Stopped
		err = s.save(c)
	}
	switch {
	case err != nil:
		slog.Error("launcher", "phase", phase, "error", err)
		s.state.Phase = launcher.Failed
		s.state.Problem = fmt.Sprintf("Projects had trouble %s. Check the logs and try again.", phase)
	case phase == launcher.Starting:
		s.state.Phase = launcher.Running
		s.state.PublicKey = view.PublicKey
		s.state.Cores = view.Cores
		s.state.Address = view.Address
	default:
		s.state.Phase = launcher.Stopped
	}
	s.notify()
}
