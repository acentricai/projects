package commands

import (
	"strings"
	"testing"

	"github.com/acentricai/projects/internal/link"
)

func TestOutcome(t *testing.T) {
	for _, tc := range []struct {
		state  link.CommandState
		reason link.StopReason
		want   string
	}{
		{Failed, "", "Could not start"},
		{link.Lost, "", "unknown"},
		{link.Stopped, link.StopTimeout, "Timed out"},
		{link.Stopped, link.StopRequested, "Stopped"},
		{link.Stopped, link.StopOutputLimit, "output limit"},
	} {
		st := Status{Command: link.Command{State: tc.state, Result: &link.CommandResult{StoppedBy: tc.reason}}}
		msg, failed := outcome(st)
		if !failed || !strings.Contains(msg, tc.want) {
			t.Fatalf("outcome %s, want %s", msg, tc.want)
		}
	}
}
