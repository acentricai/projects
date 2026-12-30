package commands

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/linktest"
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

type previewHost struct {
	*linktest.Machine
	file                     string
	pidDeadline, logDeadline time.Time
}

func (h *previewHost) OpenFile(ctx context.Context, file string, _ int64) (io.ReadCloser, error) {
	h.file = file
	h.pidDeadline, _ = ctx.Deadline()
	return io.NopCloser(strings.NewReader("1234\n")), nil
}
func (h *previewHost) OpenOutput(ctx context.Context, _ link.CommandID, _ link.OutputOptions) (io.ReadCloser, error) {
	h.logDeadline, _ = ctx.Deadline()
	return io.NopCloser(strings.NewReader(strings.Repeat("x", 4096))), nil
}

func TestRunningPreview(t *testing.T) {
	ctx := t.Context()
	h := &previewHost{Machine: &linktest.Machine{}}
	f := open(t, h, Handlers{})
	st, err := f.s.Start(ctx, Spec{Key: "preview", Machine: f.m, Kind: Owner, Script: "true"}, nil)
	check(t, err)
	st.Command.LogPath = "/job/output"
	for _, mode := range []Delivery{Immediate, Interrupted} {
		st.Mode = mode
		result := f.s.Running(ctx, st)
		if !strings.Contains(result.Result.Text, "PID file: /job/files/bash.pid") || h.file != "" || !h.logDeadline.IsZero() {
			t.Fatal("detachment must not wait for a preview")
		}
	}
	st.Mode = WaitElapsed
	start := time.Now()
	result := f.s.Running(ctx, st)
	if h.file != "/job/files/bash.pid" || h.pidDeadline.Before(start) || h.pidDeadline.After(time.Now().Add(2*time.Second)) || !h.pidDeadline.Equal(h.logDeadline) {
		t.Fatal("PID and preview must share one deadline")
	}
	header, output, ok := strings.Cut(result.Result.Text, "\n\n")
	if !ok || !result.Background || !result.Notify || !strings.Contains(header, "Bash PID and process group: 1234") || output != strings.Repeat("x", 2048) {
		t.Fatal(header, len(output))
	}
}
