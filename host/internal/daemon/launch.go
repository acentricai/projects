//go:build darwin || linux

package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	machines "github.com/acentricai/projects/internal/link"
)

// Keep the invocation deterministic for retries. Wait belongs to the caller.
// Gob preserves arbitrary argument and stdin bytes across the local pipe.
type invocation struct {
	ID         machines.CommandID
	Shell      bool
	Program    string
	Args       []string
	Cwd        string
	DefaultCwd string // A Host default, not part of the caller’s fingerprint.
	Env        []string
	Stdin      []byte
	Timeout    time.Duration
}

// Hash fields rather than gob bytes. Gob's type numbers can change between
// processes. Validation excludes NUL in all strings, and stdin comes last.
func (req invocation) fingerprint() [32]byte {
	h := sha256.New()
	field := func(s string) {
		io.WriteString(h, s)
		h.Write([]byte{0})
	}
	fmt.Fprintf(h, "%t:%d:%d:%d:", req.Shell, req.Timeout, len(req.Args), len(req.Env))
	field(req.Program)
	field(req.Cwd)
	for _, arg := range req.Args {
		field(arg)
	}
	for _, pair := range req.Env {
		field(pair)
	}
	h.Write(req.Stdin)
	var key [32]byte
	copy(key[:], h.Sum(nil))
	return key
}

func (d *Daemon) startOnce(ctx context.Context, j job, req invocation, wait time.Duration) (machines.Command, error) {
	for {
		if err := ctx.Err(); err != nil {
			return machines.Command{}, err
		}
		// Forgetting an earlier command with this ID removes the directory.
		if err := os.MkdirAll(string(j), 0700); err != nil {
			return machines.Command{}, err
		}
		lock, err := j.tryLock()
		if errors.Is(err, machines.ErrNotFound) {
			continue
		}
		if err != nil {
			return machines.Command{}, err
		}
		r, err := j.read()
		if lock != nil && errors.Is(err, machines.ErrNotFound) {
			done, err := d.launch(ctx, j, lock, req)
			lock.Close()
			if err != nil {
				return machines.Command{}, err
			}
			return d.wait(ctx, j, wait, done)
		}
		if lock != nil {
			lock.Close()
		}
		if err == nil {
			if r.Fingerprint != req.fingerprint() {
				return machines.Command{}, machines.ErrConflict
			}
			// Terminal records are immutable. Avoid decoding the same result
			// (potentially several images) again in the wait loop.
			if r.Command.State.Done() {
				if err := ctx.Err(); err != nil {
					return machines.Command{}, err
				}
				return r.Command, nil
			}
			if lock != nil || r.Command.State != machines.Starting {
				return d.wait(ctx, j, wait, nil)
			}
		} else if !errors.Is(err, machines.ErrNotFound) {
			return machines.Command{}, err
		}
		// Another caller is waiting for its worker to finish starting.
		select {
		case <-ctx.Done():
			return machines.Command{}, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// The daemon can exit immediately after the worker acknowledges startup.
// The inherited lock spans the handoff with no unlocked window.
func (d *Daemon) launch(ctx context.Context, j job, lock *os.File, req invocation) (<-chan struct{}, error) {
	// Only the caller that wins the lock for a new job needs a payload.
	req.DefaultCwd = d.folder
	var payload bytes.Buffer
	if err := gob.NewEncoder(&payload).Encode(req); err != nil {
		return nil, err
	}
	reader, ready, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	cmd := exec.Command(d.binary, "__supervise")
	cmd.Dir = string(j)
	cmd.ExtraFiles = []*os.File{lock, ready}
	if d.folder != "" {
		hold, err := Activity(filepath.Dir(d.root), false)
		if err != nil {
			ready.Close()
			return nil, machines.ErrOffline
		}
		defer hold.Close()
		cmd.Args = append(cmd.Args, "--active")
		cmd.ExtraFiles = append(cmd.ExtraFiles, hold)
	}
	cmd.Stdin = &payload
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	ready.Close()
	if err != nil {
		return nil, fmt.Errorf("%w: start supervisor: %w", machines.ErrUnavailable, err)
	}
	done := make(chan struct{})
	d.supervisors.Store(j, done)
	go func() {
		_ = cmd.Wait()
		// An ID can be reused after Forget. Never remove a later worker.
		d.supervisors.CompareAndDelete(j, done)
		close(done)
	}()
	// Canceling the caller closes only the handshake, never the process.
	stop := context.AfterFunc(ctx, func() { reader.Close() })
	defer stop()
	var status [1]byte
	_, err = io.ReadFull(reader, status[:])
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("%w: supervisor handshake: %w", machines.ErrUnavailable, err)
	}
	switch status[0] {
	case readyOK:
		return done, nil
	case readyMissing:
		return nil, fmt.Errorf("%w: executable or working directory", machines.ErrNotFound)
	case readyDenied:
		return nil, machines.ErrDenied
	default:
		return nil, fmt.Errorf("%w: could not start command", machines.ErrUnavailable)
	}
}
