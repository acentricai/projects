package adaptertest

import (
	"context"
	"os"
	"os/exec"
	"syscall"
	"testing"

	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
)

// SettingsCrash stops the process while a tool saves new settings, on both sides
// of the rename. The interrupted run keeps the settings it started with, and the
// session has either the old or the new ones. The scripted model must ask for a tool.
func SettingsCrash(t *testing.T, r adapter.Request, url string, open func(t *testing.T, home, url string) Provider) {
	t.Helper()
	ctx := t.Context()
	if when := os.Getenv("PROVIDER_TEST_SETTINGS"); when != "" {
		p := open(t, os.Getenv("PROVIDER_TEST_HOME"), os.Getenv("PROVIDER_TEST_ENDPOINT"))
		s, err := p.CreateSession(ctx, provider.SessionConfig{ID: r.SessionID, Model: r.Model, Instructions: r.Instructions, Tools: r.Tools, Settings: provider.Settings{Reasoning: provider.ReasoningLow}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Run(ctx, provider.RunRequest{Input: r.Input}, provider.Handlers{OnToolCall: func(ctx context.Context, _ provider.ToolCall) (provider.ToolResult, error) {
			faulttest.StopAt(map[string]string{"before": beforePublish, "after": afterPublish}[when])
			return provider.ToolResult{}, s.UpdateSettings(ctx, provider.SettingsPatch{Reasoning: provider.ReasoningHigh})
		}})
		t.Fatal("missed the publication", err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	testName := t.Name()
	for when, want := range map[string]struct {
		revision  uint64
		reasoning provider.Reasoning
	}{"before": {1, provider.ReasoningLow}, "after": {2, provider.ReasoningHigh}} {
		t.Run(when, func(t *testing.T) {
			ctx, home := t.Context(), t.TempDir()
			cmd := exec.CommandContext(ctx, exe, "-test.run=^"+testName+"$", "-test.timeout=25s")
			cmd.Env = append(os.Environ(), "PROVIDER_TEST_SETTINGS="+when, "PROVIDER_TEST_HOME="+home, "PROVIDER_TEST_ENDPOINT="+url, "TMPDIR="+home)
			output, err := cmd.CombinedOutput()
			if err == nil || cmd.ProcessState == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("child did not die at the publication: %v %s", err, output)
			}
			for _, step := range []string{"recover", "reopen"} {
				p := open(t, home, url)
				s, err := p.OpenSession(ctx, r.SessionID)
				if err != nil {
					t.Fatal(step, err)
				}
				if step == "recover" {
					st, err := s.Status(ctx)
					if err != nil || st.Interrupted == nil || st.Interrupted.ConfigRevision != 1 || st.Interrupted.Settings.Reasoning != provider.ReasoningLow {
						t.Fatal("changed the settings of the interrupted run", st, err)
					}
					if err := s.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
				}
				if c, err := s.Config(ctx); err != nil || uint64(c.Revision) != want.revision || c.Settings.Reasoning != want.reasoning {
					t.Fatal(step, c, err)
				}
				if err := p.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
