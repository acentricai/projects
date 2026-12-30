package host

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/acentricai/projects/host/internal/daemon"
)

func testHost(t *testing.T) *linkedHost {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state with spaces")
	d, err := daemon.OpenEmbedded(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return &linkedHost{Daemon: d, dir: dir}
}

func TestEndpointPublication(t *testing.T) {
	h := testHost(t)
	path := filepath.Join(h.dir, "tools.sock")
	t.Setenv("TOOLS_SOCKET", path)
	if err := os.Symlink("/no-longer-running", path); err != nil {
		t.Fatal(err)
	}
	first, err := h.Listen(t.Context(), "tools")
	if err != nil {
		t.Fatal(err)
	}
	second, err := h.Listen(t.Context(), "tools")
	if err != nil {
		t.Fatal(err)
	}
	first.Close()
	if ToolsSocket() != second.Addr().String() {
		t.Fatal("closing a stale listener unpublished the current one")
	}
	second.Close()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("left the current link behind")
	}

	t.Setenv("PROJECT_PROXY", "")
	network, err := h.Listen(t.Context(), "network")
	if err != nil {
		t.Fatal(err)
	}
	defer network.Close()
	if NetworkSocket() != network.Addr().String() || os.Getenv("PROJECT_PROXY") != "socks5h://localhost"+NetworkSocket() {
		t.Fatal("unsafe state path did not use private socket address")
	}
}

func TestOccupiedEndpoint(t *testing.T) {
	h := testHost(t)
	path := filepath.Join(h.dir, "tools.sock")
	ln, err := h.Listen(t.Context(), "tools")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("occupied"), 0600); err != nil {
		t.Fatal(err)
	}
	ln.Close()
	if _, err := h.Listen(t.Context(), "tools"); err == nil {
		t.Fatal("overwrote a regular file")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "occupied" {
		t.Fatal("lost an unrelated file")
	}
}
