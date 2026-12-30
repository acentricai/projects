package testkit

import (
	"reflect"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
)

// CheckContext compares the durable receipt with the run that produced it.
func CheckContext(t *testing.T, p provider.Provider, id string, result provider.Result) {
	t.Helper()
	s, err := p.SessionStatus(t.Context(), id)
	if err != nil || s.LastCommitted == nil || s.LastCommitted.RunID != result.RunID ||
		!reflect.DeepEqual(s.LastCommitted.Context, result.Context) {
		t.Fatalf("context for session %q does not match run %q: %+v %v", id, result.RunID, s.LastCommitted, err)
	}
}
