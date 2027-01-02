//go:build darwin || linux

package daemon

import (
	"bytes"
	"encoding/gob"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	machines "github.com/acentricai/projects/internal/link"
)

const (
	readyOK byte = iota
	readyMissing
	readyDenied
	readyFailed
)

const stopGrace = 5 * time.Second

// Supervise is the private child-process entry point for host.
// Descriptor 3 owns the job lock, 4 reports startup to the submitting daemon.
// Neither is inherited by the command itself.
func Supervise() error {
	lock := os.NewFile(3, "lock")
	ready := os.NewFile(4, "ready")
	syscall.CloseOnExec(3)
	syscall.CloseOnExec(4)
	defer lock.Close()
	defer ready.Close()
	err := runWorker(ready)
	if err != nil {
		status := readyFailed
		switch {
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, exec.ErrNotFound):
			status = readyMissing
		case errors.Is(err, fs.ErrPermission):
			status = readyDenied
		}
		_, _ = ready.Write([]byte{status})
	}
	return err
}

func runWorker(ready *os.File) error {
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	j := job(dir)
	var req invocation
	if err := gob.NewDecoder(os.Stdin).Decode(&req); err != nil {
		return err
	}
	// Resolve PATH and relative executables in the command's environment.
	// The supervisor is a dedicated process, so changes here are per-command.
	var gitName, gitEmail string
	for _, pair := range req.Env {
		name, value, _ := strings.Cut(pair, "=")
		switch name {
		case machines.GitNameEnv:
			gitName = value
			continue
		case machines.GitEmailEnv:
			gitEmail = value
			continue
		}
		if err := os.Setenv(name, value); err != nil {
			return err
		}
	}
	cwd := req.Cwd
	if cwd == "" {
		cwd = req.DefaultCwd
	}
	if cwd == "" || cwd == "~" || strings.HasPrefix(cwd, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		cwd = home + strings.TrimPrefix(cwd, "~")
	}
	if err := os.Chdir(cwd); err != nil {
		return err
	}
	if err := os.Setenv("PWD", cwd); err != nil {
		return err
	}
	// A resubmission after a failed start finds the directory in place.
	if err := os.Mkdir(j.path("files"), 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if err := os.Setenv(machines.FilesDirEnv, j.path("files")); err != nil {
		return err
	}
	cmd := exec.Command(req.Program, req.Args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdin = bytes.NewReader(req.Stdin)
	// Bound pipe draining if a background descendant inherited a descriptor.
	cmd.WaitDelay = time.Second
	capture, err := newCapture(j, machines.MaxOutputBytes)
	if err != nil {
		return err
	}
	defer capture.close()
	cmd.Stdout = streamWriter{capture, capture.stdout}
	cmd.Stderr = streamWriter{capture, capture.stderr}
	start := time.Now()
	r := record{Fingerprint: req.fingerprint(), Command: machines.Command{
		ID: req.ID, State: machines.Starting, StartedAt: start, LogPath: j.path("combined.log"),
	}}
	// Publish intent before the process can have any side effects.
	if err := j.save(r); err != nil {
		return err
	}
	j.gitDefaults(gitName, gitEmail)
	if err := cmd.Start(); err != nil {
		// No process was started. The caller may correct and resubmit.
		if removeErr := os.Remove(j.path("state.json")); removeErr != nil {
			return removeErr
		}
		return err
	}
	r.Command.State = machines.Running
	if err := j.save(r); err != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		return err
	}
	// A launcher that disconnected before this write cannot cancel the work.
	_, _ = ready.Write([]byte{readyOK})
	ready.Close()

	reason := monitor(j, cmd, start, req.Timeout, capture)
	// The record must never claim a complete result when a log failed. On
	// lock release the daemon reconciles it as lost with any recoverable tail.
	if capture.writeErr != nil {
		return capture.writeErr
	}
	duration := time.Since(start)
	result, err := summarize(r.Command.LogPath, capture.counts)
	if err != nil {
		return err
	}
	result.Duration = duration
	result.Files = j.files()
	if len(result.Files) == 0 {
		_ = os.Remove(j.path("files"))
	}
	code := exitCode(cmd.ProcessState)
	result.ExitCode = &code
	result.StoppedBy = reason
	r.Command.Result = result
	r.Command.State = machines.Exited
	if reason != "" {
		r.Command.State = machines.Stopped
	}
	return j.save(r)
}

func exitCode(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return state.ExitCode()
}

// monitor owns process-group termination. An exited leader can still have
// children ignoring TERM, so check the group before reporting a stopped job.
func monitor(j job, cmd *exec.Cmd, start time.Time, timeout time.Duration, capture *capture) machines.StopReason {
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	var deadline <-chan time.Time
	if timeout > 0 {
		timer := time.NewTimer(timeout - time.Since(start))
		defer timer.Stop()
		deadline = timer.C
	}
	stopPath := j.path("stop")
	var reason machines.StopReason
	for reason == "" {
		select {
		case <-done:
			select {
			case <-capture.halt:
				reason = machines.StopOutputLimit
			default:
				return ""
			}
		case <-capture.halt:
			reason = machines.StopOutputLimit
		case <-deadline:
			reason = machines.StopTimeout
		case <-tick.C:
			if _, err := os.Stat(stopPath); err == nil {
				reason = machines.StopRequested
			}
		}
	}
	group := -cmd.Process.Pid
	_ = syscall.Kill(group, syscall.SIGTERM)
	grace := time.NewTimer(stopGrace)
	defer grace.Stop()
	for syscall.Kill(group, 0) == nil {
		select {
		case <-grace.C:
			_ = syscall.Kill(group, syscall.SIGKILL)
			<-done
			return reason
		case <-tick.C:
		}
	}
	<-done
	return reason
}
