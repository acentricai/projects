//go:build darwin || linux

package connection

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/acentricai/projects/host/internal/host"
)

// A named pipe is both a stop button and proof of life. Open both ends
// before fork; the Host inherits them together on fd 3. Losing its parent
// does not cause EOF. Its replacement can stop even a child still starting,
// without ever sending a signal to a PID read from disk.
const pipeName = "retire"

func RunMember(ctx context.Context, dir string) error {
	syscall.CloseOnExec(3)
	pipe := os.NewFile(3, pipeName)
	defer pipe.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		var b [1]byte
		_, _ = io.ReadFull(pipe, b[:])
		cancel()
	}()
	data, err := os.ReadFile(filepath.Join(dir, record))
	if err != nil {
		return err
	}
	var m member
	if err = json.Unmarshal(data, &m); err != nil {
		return err
	}
	return host.Service(ctx, dir, os.Stdout, m.Folder, m.Port)
}

// Called under the connection lock before any children are started.
func retire(ctx context.Context, dir string) error {
	path := filepath.Join(dir, pipeName)
	if err := syscall.Mkfifo(path, 0600); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	sent := false
	for {
		file, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if errors.Is(err, syscall.ENXIO) { // No reader remains.
			return nil
		}
		if err != nil {
			return err
		}
		if !sent {
			_, err = file.Write([]byte{1})
			sent = true
		}
		file.Close()
		if err != nil && !errors.Is(err, syscall.EPIPE) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

type process struct {
	cancel context.CancelFunc
	done   chan struct{}
	mu     sync.Mutex
	ready  chan struct{}
	socket string
	pid    int
}

func supervise(dir string) *process {
	ctx, cancel := context.WithCancel(context.Background())
	p := &process{cancel: cancel, done: make(chan struct{}), ready: make(chan struct{})}
	go func() {
		defer close(p.done)
		for ctx.Err() == nil {
			p.run(ctx, dir)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}()
	return p
}

func (p *process) run(ctx context.Context, dir string) {
	bin, err := os.Executable()
	if err != nil {
		return
	}
	pipe, err := os.OpenFile(filepath.Join(dir, pipeName), os.O_RDWR, 0)
	if err != nil {
		return
	}
	defer pipe.Close()
	cmd := exec.CommandContext(ctx, bin, "__member", dir)
	cmd.ExtraFiles = []*os.File{pipe}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 15 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	if err = cmd.Start(); err != nil {
		return
	}
	var route host.Route
	if json.NewDecoder(stdout).Decode(&route) != nil || route.Mode != "local" {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return
	}
	p.mu.Lock()
	p.socket, p.pid = route.Address, cmd.Process.Pid
	close(p.ready)
	p.mu.Unlock()
	_ = cmd.Wait()
	p.mu.Lock()
	p.socket, p.pid = "", 0
	p.ready = make(chan struct{})
	p.mu.Unlock()
	// SIGKILL skips the Host's own cleanup.
	_ = os.Remove(route.Address)
	_ = os.Remove(filepath.Dir(route.Address))
}

func (p *process) wait(ctx context.Context) (string, int, error) {
	for {
		p.mu.Lock()
		socket, pid, ready := p.socket, p.pid, p.ready
		p.mu.Unlock()
		if pid != 0 {
			return socket, pid, nil
		}
		select {
		case <-ctx.Done():
			return "", 0, ctx.Err()
		case <-p.done:
			return "", 0, os.ErrClosed
		case <-ready:
		}
	}
}

func (p *process) address() string { p.mu.Lock(); defer p.mu.Unlock(); return p.socket }
