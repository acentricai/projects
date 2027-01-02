//go:build darwin || linux

package connection

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	"github.com/acentricai/projects/host/internal/daemon"
	"github.com/acentricai/projects/host/internal/host"
)

// Only the connection schedules expiry. A zero deadline preserves the
// original explicit-stop behavior for clients that do not send a lease.
func (c *Connection) schedule(m *member) {
	if m.timer != nil {
		m.timer.Stop()
	}
	if m.Until.IsZero() {
		return
	}
	m.timer = time.AfterFunc(time.Until(m.Until), func() { c.expire(m) })
}

func (c *Connection) expire(m *member) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lock == nil || m.child == nil || m.Until.IsZero() || time.Now().Before(m.Until) {
		return
	}
	hold, err := daemon.Activity(m.dir, true)
	if err != nil {
		m.timer = time.AfterFunc(time.Second, func() { c.expire(m) })
		return
	}
	defer hold.Close()
	// With the exclusive lock there is nothing to stop except the Host.
	until := m.Until
	m.Until = time.Time{}
	m.Running = false
	if err := host.WriteState(m.dir, record, m); err != nil {
		m.Until = until
		m.Running = true
		m.timer = time.AfterFunc(time.Second, func() { c.expire(m) })
		return
	}
	m.child.cancel()
	<-m.child.done
	m.child = nil
	c.power()
}

const setting = "awake.json"

func (c *Connection) readSetting() error {
	data, err := os.ReadFile(filepath.Join(filepath.Dir(c.root), setting))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(data, &c.awake)
}

func (c *Connection) setAwake(on bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lock == nil {
		return os.ErrClosed
	}
	if err := host.WriteState(filepath.Dir(c.root), setting, on); err != nil {
		return err
	}
	c.awake = on
	c.power()
	return nil
}

// Ask the OS not to sleep while there is work. A platform without a power
// service (e.g. a headless server) can still run commands normally.
func (c *Connection) power() {
	active := false
	if c.awake {
		for _, m := range c.members {
			if m.child != nil {
				active = true
				break
			}
		}
	}
	if !active {
		if c.release != nil {
			c.release()
			c.release = nil
		}
		return
	}
	if c.release != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.CommandContext(ctx, "/usr/bin/caffeinate", "-i", "-w", strconv.Itoa(os.Getpid()))
	} else {
		cmd = exec.CommandContext(ctx, "/usr/bin/systemd-inhibit", "--what=sleep", "--who=Projects", "--why=Running member work", "/bin/cat")
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return
	}
	if err = cmd.Start(); err != nil {
		stdin.Close()
		cancel()
		return
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	c.release = func() { stdin.Close(); cancel(); <-done }
}
