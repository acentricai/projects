//go:build stress && e2e

package claude

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/testkit"
)

func TestStressClaude(t *testing.T) {
	start, n := fixtureWithRuntime(t, provider.RuntimeOptions{MaxConcurrentRuns: 3}, func(_ int, r wire) string {
		if strings.Contains(string(r.Messages), "tool_result") {
			return "ok"
		}
		return lookup
	})
	p := start()
	wrapper := filepath.Join(p.home, "workers.mjs")
	script := fmt.Sprintf("import {appendFileSync} from 'node:fs'; appendFileSync('workers',process.pid+'\\n'); await import(%q);", p.host)
	if err := os.WriteFile(wrapper, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	p.host = wrapper
	testkit.Stress(t, p, example("stress", "wait"))
	if n.Load() != 21 {
		t.Fatal("unexpected inference", n.Load())
	}
	data, err := os.ReadFile(filepath.Join(p.work(), "workers"))
	if err != nil {
		t.Fatal(err)
	}
	pids := strings.Fields(string(data))
	if len(pids) != 12 {
		t.Fatal("unexpected workers", len(pids))
	}
	for _, id := range pids {
		pid, err := strconv.Atoi(id)
		if err != nil || pid <= 1 || syscall.Kill(pid, 0) != syscall.ESRCH {
			t.Fatalf("worker still present %q", id)
		}
	}
}
