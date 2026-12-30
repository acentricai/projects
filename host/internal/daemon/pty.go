//go:build darwin || linux

package daemon

import (
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"

	machines "github.com/acentricai/projects/internal/link"
)

// Register a nonblocking duplicate with Go's poller. The original PTY can
// otherwise stay stuck in Read or Write after a detach or a process exit.
func startPTY(cmd *exec.Cmd, size machines.TerminalSize) (*os.File, error) {
	master, slave, err := pty.Open()
	if err != nil {
		return nil, err
	}
	defer master.Close()
	defer slave.Close()
	if err := pty.Setsize(master, &pty.Winsize{Cols: size.Cols, Rows: size.Rows}); err != nil {
		return nil, err
	}
	fd, err := unix.FcntlInt(master.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	if err := unix.SetNonblock(fd, true); err != nil {
		unix.Close(fd)
		return nil, err
	}
	file := os.NewFile(uintptr(fd), master.Name())
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := cmd.Start(); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

// A job-control shell can give the foreground to a separate process group.
func (s *session) hangup() {
	groups := []int{s.cmd.Process.Pid}
	if fg, err := unix.IoctlGetInt(int(s.master.Fd()), unix.TIOCGPGRP); err == nil && fg > 1 && fg != groups[0] {
		groups = append(groups, fg)
	}
	for _, group := range groups {
		_ = syscall.Kill(-group, syscall.SIGHUP)
	}
	deadline := time.Now().Add(time.Second)
	for _, group := range groups {
		for syscall.Kill(-group, 0) == nil {
			if time.Now().After(deadline) {
				_ = syscall.Kill(-group, syscall.SIGKILL)
				break
			}
			time.Sleep(pollInterval)
		}
	}
}
