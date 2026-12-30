//go:build e2e

package codex

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"syscall"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
)

// Kill a process while a tool handler persists new preferences. The run
// marker must keep the old choices on either side of atomic publication.
func TestSettingsCrash(t *testing.T) {
	ctx := t.Context()
	if when := os.Getenv("PROVIDER_SETTINGS_CRASH"); when != "" {
		p := openFixture(t, Options{Profile: provider.Profile{Home: os.Getenv("PROVIDER_TEST_HOME")}}, os.Getenv("PROVIDER_TEST_ENDPOINT"))
		r := request("managed")
		s, err := p.CreateSession(ctx, provider.SessionConfig{ID: r.SessionID, Model: r.Model, Tools: r.Tools, Settings: provider.Settings{Reasoning: provider.ReasoningLow}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Run(ctx, provider.RunRequest{Input: "start"}, provider.Handlers{OnToolCall: func(ctx context.Context, _ provider.ToolCall) (provider.ToolResult, error) {
			checkpoint.OnPublicationForTest(func(point string) {
				if point == when {
					_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
					select {} // Delivery can be asynchronous. Never advance to the rename.
				}
			})
			return provider.ToolResult{}, s.UpdateSettings(ctx, provider.SettingsPatch{Reasoning: provider.ReasoningHigh})
		}})
		t.Fatal("missed publication", err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, when := range []string{"before", "after"} {
		o := Options{Profile: provider.Profile{Home: t.TempDir()}}
		url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, in inference) { emit(w, 250, call("read")) })
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestSettingsCrash$", "-test.timeout=20s")
		cmd.Env = append(os.Environ(), "PROVIDER_SETTINGS_CRASH="+when, "PROVIDER_TEST_HOME="+o.Home, "PROVIDER_TEST_ENDPOINT="+url, "TMPDIR="+o.Home)
		output, err := cmd.CombinedOutput()
		if err == nil || cmd.ProcessState == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("%s: %v %s", when, err, output)
		}
		p := openFixture(t, o, url)
		s, err := p.OpenSession(ctx, "managed")
		if err != nil {
			t.Fatal(err)
		}
		st, err := s.Status(ctx)
		if err != nil || st.Interrupted == nil || st.Interrupted.ConfigRevision != 1 || st.Interrupted.Settings.Reasoning != provider.ReasoningLow {
			t.Fatal(st, err)
		}
		if err := s.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		p.Close()
		p = openFixture(t, o, url)
		s, err = p.OpenSession(ctx, "managed")
		if err != nil {
			t.Fatal(err)
		}
		c, err := s.Config(ctx)
		if err != nil || when == "before" && (c.Revision != 1 || c.Settings.Reasoning != "low") || when == "after" && (c.Revision != 2 || c.Settings.Reasoning != "high") {
			t.Fatal(c, err)
		}
		p.Close()
	}
}
