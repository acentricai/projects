// Package faulttest arms the points of package fault. Only tests and core-dev
// may import it, which dev/archcheck enforces.
package faulttest

import (
	"os"
	"sync"
	"syscall"
	"testing"

	"github.com/acentricai/projects/core/internal/fault/internal/hook"
)

// StopAt kills this process, without any cleanup, the first time it reaches the
// point. An empty name does nothing.
func StopAt(point string) {
	if point == "" {
		return
	}
	stop := func(name string) {
		if name == point {
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			select {} // The signal may arrive a moment later.
		}
	}
	hook.Armed.Store(&stop)
}

// Block holds the first caller that reaches the point. Wait for reached, look at
// the state in between, then call release. The test ends the block by itself.
func Block(t *testing.T, point string) (reached <-chan struct{}, release func()) {
	t.Helper()
	at, done := make(chan struct{}), make(chan struct{})
	release = sync.OnceFunc(func() { close(done) })
	var once sync.Once
	block := func(name string) {
		if name == point {
			once.Do(func() { close(at); <-done })
		}
	}
	if !hook.Armed.CompareAndSwap(nil, &block) {
		t.Fatal("another point is armed")
	}
	t.Cleanup(func() { release(); hook.Armed.Store(nil) })
	return at, release
}
