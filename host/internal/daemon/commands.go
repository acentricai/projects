//go:build darwin || linux

package daemon

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
	"unicode/utf8"

	machines "github.com/acentricai/projects/internal/link"
)

const pollInterval = 20 * time.Millisecond

func (d *Daemon) Bash(ctx context.Context, script string, opts machines.RunOptions) (machines.Command, error) {
	if err := machines.ValidateBash(script, opts); err != nil {
		return machines.Command{}, err
	}
	return d.submit(ctx, invocation{Shell: true, Program: "/bin/bash", Args: []string{"-c", script}}, opts)
}

func (d *Daemon) Exec(ctx context.Context, program string, args []string, opts machines.RunOptions) (machines.Command, error) {
	if err := machines.ValidateExec(program, args, opts); err != nil {
		return machines.Command{}, err
	}
	return d.submit(ctx, invocation{Program: program, Args: args}, opts)
}

func (d *Daemon) submit(ctx context.Context, req invocation, opts machines.RunOptions) (machines.Command, error) {
	if err := ctx.Err(); err != nil {
		return machines.Command{}, err
	}
	if !utf8.ValidString(string(opts.ID)) {
		return machines.Command{}, fmt.Errorf("%w: command ID must be UTF-8", machines.ErrInvalid)
	}
	req.ID, req.Cwd, req.Stdin, req.Timeout = opts.ID, opts.Cwd, opts.Stdin, opts.Timeout
	if req.Cwd == "" {
		req.Cwd = d.folder
	}
	for name, value := range opts.Env {
		req.Env = append(req.Env, name+"="+value)
	}
	sort.Strings(req.Env)
	return d.startOnce(ctx, d.job(opts.ID), req, opts.Wait)
}

// WaitCommand returns a snapshot when the command finishes or wait expires.
func (d *Daemon) WaitCommand(ctx context.Context, id machines.CommandID, wait time.Duration) (machines.Command, error) {
	if err := id.Validate(); err != nil {
		return machines.Command{}, err
	}
	if wait < 0 {
		return machines.Command{}, fmt.Errorf("%w: negative wait", machines.ErrInvalid)
	}
	return d.wait(ctx, d.job(id), wait, nil)
}

// For a new command the reaper can wake us as soon as the worker exits.
// Polling still covers retries, reopened daemons and a slow worker shutdown.
func (d *Daemon) wait(ctx context.Context, j job, wait time.Duration, done <-chan struct{}) (machines.Command, error) {
	deadline := time.Now().Add(wait)
	for {
		if err := ctx.Err(); err != nil {
			return machines.Command{}, err
		}
		r, err := d.snapshot(j)
		left := time.Until(deadline)
		if err != nil || r.Command.State.Done() || left <= 0 {
			return r.Command, err
		}
		select {
		case <-ctx.Done():
			return machines.Command{}, ctx.Err()
		case <-done:
			done = nil
		case <-time.After(min(left, pollInterval)):
		}
	}
}

// StopCommand persists intent. Only the supervisor signals its own process
// group. Reopening the daemon never sends signals to a PID found on disk.
func (d *Daemon) StopCommand(ctx context.Context, id machines.CommandID) error {
	c, err := d.WaitCommand(ctx, id, 0)
	if err != nil || c.State.Done() {
		return err
	}
	return os.WriteFile(d.job(id).path("stop"), nil, 0600)
}

// ForgetCommand removes a command that is not running. Its ID is then
// unknown and can start a new command.
func (d *Daemon) ForgetCommand(ctx context.Context, id machines.CommandID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	j := d.job(id)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := d.forget(j, time.Time{})
		if !errors.Is(err, machines.ErrConflict) {
			return err
		}
		// A supervisor keeps its lock for a moment after it records the outcome.
		if r, readErr := j.read(); readErr != nil || !r.Command.State.Done() {
			return err
		}
		select {
		case <-ctx.Done():
		case <-time.After(pollInterval):
		}
	}
}

// StopAll stops the durable supervisors after their Host has exited, when
// no new job can start. The inherited lock covers even a launch that has not
// published its first record. Detached descendants are not supervised.
func StopAll(ctx context.Context, stateDir string) error {
	root := filepath.Join(stateDir, "commands")
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	var pending []job
	for _, entry := range entries {
		if !entry.IsDir() || len(entry.Name()) != sha256.Size*2 {
			continue
		}
		j := job(filepath.Join(root, entry.Name()))
		lock, err := j.tryLock()
		if err != nil {
			return err
		}
		if lock != nil {
			lock.Close()
			continue
		}
		if err = os.WriteFile(j.path("stop"), nil, 0600); err != nil {
			return err
		}
		pending = append(pending, j)
	}
	for _, j := range pending {
		for {
			lock, err := j.tryLock()
			if err != nil {
				return err
			}
			if lock != nil {
				lock.Close()
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(pollInterval):
			}
		}
	}
	return nil
}
