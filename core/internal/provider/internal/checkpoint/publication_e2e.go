//go:build e2e

package checkpoint

import "sync/atomic"

// Only disposable crash-test processes install a hook. Ordinary SDK builds
// have no hook or environment-controlled exit path.
var testHook atomic.Pointer[func(string)]

func OnPublicationForTest(f func(string)) {
	testHook.Store(&f)
}

func publicationPoint(stage string) {
	if f := testHook.Load(); f != nil {
		(*f)(stage)
	}
}
