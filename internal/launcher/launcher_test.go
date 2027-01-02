package launcher_test

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/acentricai/projects/internal/launcher"
	"github.com/acentricai/projects/internal/launcher/launchertest"
)

func TestStandIn(t *testing.T) {
	launchertest.Run(t, func(*testing.T) launchertest.Setup { return launchertest.New().Setup() })
}

// The same over the socket, as every caller uses it.
func TestSocket(t *testing.T) {
	launchertest.Run(t, func(t *testing.T) launchertest.Setup {
		dir, err := os.MkdirTemp("", "launcher") // Short enough for a socket on a Mac.
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		ln, err := net.Listen("unix", filepath.Join(dir, launcher.Socket))
		if err != nil {
			t.Fatal(err)
		}
		s := launchertest.New().Setup()
		srv := &http.Server{Handler: launcher.Handler(s.Service)}
		go srv.Serve(ln)
		t.Cleanup(func() { srv.Close() })
		s.Service = launcher.Dial(filepath.Join(dir, launcher.Socket))
		return s
	})
}

func TestNoLauncher(t *testing.T) {
	if _, err := launcher.Dial(filepath.Join(t.TempDir(), launcher.Socket)).State(t.Context(), 0); err == nil {
		t.Fatal("somebody answered")
	}
}
