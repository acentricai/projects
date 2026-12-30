package fault_test

import (
	"testing"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
)

func TestBlock(t *testing.T) {
	fault.Point("fault/test/here") // Does nothing while nothing is armed.
	reached, release := faulttest.Block(t, "fault/test/here")
	passed := make(chan struct{})
	go func() {
		fault.Point("fault/test/elsewhere")
		fault.Point("fault/test/here")
		close(passed)
	}()
	<-reached
	select {
	case <-passed:
		t.Fatal("did not block")
	default:
	}
	release()
	<-passed
	fault.Point("fault/test/here") // Only the first caller is held.
}
