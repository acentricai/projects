package codex_test

import (
	"testing"

	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/loop/looptest"
	"github.com/acentricai/projects/core/internal/provider/codex"
)

func TestLoopAdoption(t *testing.T) {
	looptest.Adoption(t, "codex", "gpt-6.3-astra", codex.LoopFixture, faulttest.StopAt)
}
