package adaptertest

import (
	"os"
	"os/exec"
	"syscall"
	"testing"

	"github.com/acentricai/projects/core/internal/fault/faulttest"
)

// StopIn runs fn in a second process, which dies without any cleanup when it
// reaches the point. fn may only use what it finds under home. A test can call
// this once, because the second process repeats the test from its start.
func StopIn(t *testing.T, home, point string, fn func(home string)) {
	t.Helper()
	if os.Getenv("PROVIDER_TEST_STOP") != "" {
		faulttest.StopAt(os.Getenv("PROVIDER_TEST_STOP"))
		fn(os.Getenv("PROVIDER_TEST_HOME"))
		t.Fatal("missed the point")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^"+t.Name()+"$", "-test.timeout=25s")
	cmd.Env = append(os.Environ(), "PROVIDER_TEST_STOP="+point, "PROVIDER_TEST_HOME="+home)
	output, err := cmd.CombinedOutput()
	if err == nil || cmd.ProcessState == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("did not stop at %s: %v %s", point, err, output)
	}
}
