package claude

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
)

// provider/versions.go decides the versions. npm installs what these files say.
func TestVersions(t *testing.T) {
	for _, name := range []string{"host.mjs", "models.mjs"} {
		if data, err := fs.ReadFile(Files(), name); err != nil || len(data) == 0 {
			t.Fatal(name, err)
		}
	}
	read := func(name string, v any) {
		data, err := fs.ReadFile(Files(), name)
		if err != nil || json.Unmarshal(data, v) != nil {
			t.Fatal(name, err)
		}
	}
	var pkg struct{ Dependencies map[string]string }
	var lock struct {
		Packages map[string]struct{ Version string }
	}
	read("package.json", &pkg)
	read("package-lock.json", &lock)
	for name, want := range map[string]string{
		"@anthropic-ai/claude-agent-sdk": provider.ClaudeVersion,
		"@modelcontextprotocol/sdk":      provider.ClaudeMCPVersion,
	} {
		if got := pkg.Dependencies[name]; got != want {
			t.Errorf("package.json has %s %q, versions.go %q", name, got, want)
		}
		if got := lock.Packages["node_modules/"+name].Version; got != want {
			t.Errorf("package-lock.json has %s %q, versions.go %q", name, got, want)
		}
	}
	for _, platform := range []string{"linux-x64", "linux-arm64", "darwin-x64", "darwin-arm64"} {
		if got := lock.Packages["node_modules/@anthropic-ai/claude-agent-sdk-"+platform].Version; got != provider.ClaudeVersion {
			t.Errorf("package-lock.json has the native program for %s %q, want %q", platform, got, provider.ClaudeVersion)
		}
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
