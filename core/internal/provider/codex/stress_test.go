//go:build stress && e2e

package codex

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
)

func TestStressCodex(t *testing.T) {
	var calls atomic.Int32
	p := fixtureWithOptions(t, Options{Profile: provider.Profile{Home: t.TempDir()}, Runtime: provider.RuntimeOptions{MaxConcurrentRuns: 3}, MaxIdleThreads: 2}, func(w http.ResponseWriter, r *http.Request, in inference) {
		calls.Add(1)
		for _, item := range in.Input {
			if item.Type == "function_call_output" {
				emit(w, 120, message("ok"))
				return
			}
		}
		emit(w, 100, call("wait"))
	})
	first := currentServer(p)
	testkit.Stress(t, p, request("stress"))
	waitStopped(t, first)
	if currentServer(p) != nil || calls.Load() != 21 {
		t.Fatal("leaked worker or unexpected inference", calls.Load())
	}
}
