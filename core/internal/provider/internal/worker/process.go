// Package worker owns the lifetime of an isolated native process group.
package worker

import (
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
)

// Process is the protocol writer and owner of one guarded worker.
// Call Wait once. Read output independently, including during callbacks.
type Process struct {
	io.Writer
	cmd        *exec.Cmd
	control    *os.File
	guardDone  chan struct{}
	closeInput func() error
}

// The guard joins only the worker's private process group. Its control pipe
// has one writer, in the application. On application death it kills its own
// group without relying on a PID file, timers, or a responsive native host.
//
// FD 3 holds a duplicate of the protocol writer. This keeps native stdin
// open during a crash until the group dies. Otherwise a disconnected tool
// can turn into a synthetic result and cause another model request. An
// intentional Close releases FD 3 but keeps monitoring the worker.
const guardScript = `
if IFS= read -r line; then
  exec 3>&-
  IFS= read -r line
fi
kill -KILL 0
`

func Start(cmd *exec.Cmd) (*Process, *os.File, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if cmd.Cancel != nil {
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	}
	parent, control, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	defer parent.Close()
	input, err := cmd.StdinPipe()
	if err != nil {
		control.Close()
		return nil, nil, err
	}
	output, writer, err := os.Pipe()
	if err != nil {
		control.Close()
		input.Close()
		return nil, nil, err
	}
	cmd.Stdout = writer
	err = cmd.Start()
	writer.Close()
	if err != nil {
		control.Close()
		input.Close()
		output.Close()
		return nil, nil, err
	}
	guard := exec.Command("/bin/sh", "-c", guardScript)
	guard.Env = []string{}
	guard.Stdin = parent
	guard.ExtraFiles = []*os.File{input.(*os.File)}
	guard.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: cmd.Process.Pid}
	if err = guard.Start(); err != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		control.Close()
		output.Close()
		return nil, nil, err
	}
	p := &Process{Writer: input, cmd: cmd, control: control, guardDone: make(chan struct{})}
	p.closeInput = sync.OnceValue(func() error {
		_, _ = control.WriteString("close\n")
		return input.Close()
	})
	go func() {
		_ = guard.Wait()
		// A worker cannot safely stay active without its guard.
		_ = cmd.Process.Kill()
		close(p.guardDone)
	}()
	return p, output, nil
}

func (p *Process) Close() error { return p.closeInput() }

// Wait also stops descendants that outlived their host. Otherwise even a
// successful exit can leave a child holding the protocol pipe open forever.
func (p *Process) Wait() error {
	err := p.cmd.Wait()
	_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	p.control.Close()
	<-p.guardDone
	return err
}
