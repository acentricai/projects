//go:build darwin || linux

package daemon

import (
	"context"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// RunHelper handles the supervisor child process of an embedded daemon.
// Call it at the start of main, before parsing arguments or opening
// application state. If handled is true, exit with the returned error status.
// Use OpenEmbedded to run the supervisor with this executable.
func RunHelper() (handled bool, err error) {
	if len(os.Args) == 2 && os.Args[1] == "__probe" {
		return true, nil
	}
	if len(os.Args) == 3 && os.Args[1] == "__supervise" && os.Args[2] == "--active" {
		// A managed command holds fd 5, never its detached descendants.
		syscall.CloseOnExec(5)
		defer os.NewFile(5, "activity").Close()
		return true, Supervise()
	}
	if len(os.Args) == 2 && os.Args[1] == "__supervise" {
		return true, Supervise()
	}
	return false, nil
}

// CheckProcess uses the supervisor executable, without a shell or a job.
// Even Start can block under memory pressure. Don't wait for it on the RPC
// goroutine or accumulate more blocked forks while the first is outstanding.
func (d *Daemon) CheckProcess(ctx context.Context) bool {
	if !d.probing.CompareAndSwap(false, true) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	done := make(chan bool, 1)
	go func() {
		defer d.probing.Store(false)
		done <- exec.CommandContext(ctx, d.binary, "__probe").Run() == nil
	}()
	select {
	case ok := <-done:
		return ok
	case <-ctx.Done():
		return false
	}
}
