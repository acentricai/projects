//go:build e2e && slow

package claude

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

func TestDelayedTool(t *testing.T) {
	start, n := fixture(t, func(i int, r wire) string {
		if i == 1 {
			return lookup
		}
		if i != 2 || !strings.Contains(string(r.Messages), "late-label") {
			t.Errorf("continued without application result %s", r.Messages)
		}
		return "done"
	})
	p := start()
	res, err := p.Run(t.Context(), example("slow", "lookup"), provider.Handlers{
		OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
			select {
			case <-time.After(95 * time.Second):
				return provider.ToolResult{Text: "late-label"}, nil
			case <-ctx.Done():
				return provider.ToolResult{}, ctx.Err()
			}
		},
	})
	if err != nil || n.Load() != 2 || res.Text != "done" {
		t.Fatal(err, n.Load())
	}
}
