package claude

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestFiles(t *testing.T) {
	for _, name := range []string{"host.mjs", "models.mjs", "package.json"} {
		if data, err := fs.ReadFile(Files(), name); err != nil || len(data) == 0 {
			t.Fatal(name, err)
		}
	}
	data, err := fs.ReadFile(Files(), "package-lock.json")
	if err != nil {
		t.Fatal(err)
	}
	var lock struct {
		Packages map[string]struct{ Version string }
	}
	if err := json.Unmarshal(data, &lock); err != nil {
		t.Fatal(err)
	}
	if v := lock.Packages["node_modules/@anthropic-ai/claude-agent-sdk"].Version; v != Version {
		t.Fatalf("lock file has Agent SDK %q, want %q", v, Version)
	}
}

func TestNodePath(t *testing.T) {
	opts := testProfile(t)
	t.Setenv("PATH", t.TempDir())
	if _, err := NewAuthenticator(opts); err == nil {
		t.Fatal("found node outside PATH")
	}
	opts.NodePath = filepath.Join(opts.SDKDir, "node")
	auth, err := NewAuthenticator(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer auth.Close()
	opts.NodePath = filepath.Join(opts.SDKDir, "missing")
	if _, err := NewAuthenticator(opts); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
