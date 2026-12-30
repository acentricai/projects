package antigravity

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
)

func TestStressAntigravity(t *testing.T) {
	p := fixtureWithRuntime(t, provider.RuntimeOptions{MaxConcurrentRuns: 3})()
	worker := p.Provider.(*Provider)
	worker.env = append(worker.env, "TRACK_ACP_LISTENERS=1")
	adaptertest.Stress(t, p, fixtureRequest("run"))
	paths, err := filepath.Glob(filepath.Join(p.work, "listener-*"))
	if err != nil || len(paths) != 12 {
		t.Fatalf("listeners %d, err %v", len(paths), err)
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		addr := strings.TrimSuffix(strings.TrimPrefix(string(data), "http://"), "/mcp")
		if !strings.HasPrefix(addr, "127.0.0.1:") {
			t.Fatal("unexpected address")
		}
		if c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond); err == nil {
			c.Close()
			t.Fatalf("MCP listener still open %s", addr)
		}
	}
}
