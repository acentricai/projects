package claude_test

import (
	"testing"

	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/loop/looptest"
	"github.com/acentricai/projects/core/internal/provider/claude"
)

func TestLoopAdoption(t *testing.T) {
	looptest.Adoption(t, "claude", "claude-sonnet-5-6", claude.LoopFixture, faulttest.StopAt)
}
