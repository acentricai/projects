package provider_test

import (
	"encoding/hex"
	"flag"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/claude"
)

func nodeVersion(t *testing.T) string {
	data, err := os.ReadFile("../../../.node-version")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

func TestProgramPins(t *testing.T) {
	for _, system := range []string{"linux", "darwin"} {
		for _, arch := range []string{"amd64", "arm64"} {
			programs, err := provider.ProgramsFor(system, arch)
			if err != nil {
				t.Fatal(err)
			}
			for name, version := range map[string]string{"codex": provider.CodexVersion, "antigravity": provider.AntigravityVersion, "node": nodeVersion(t), "claude": provider.ClaudeVersion} {
				p := programs[name]
				found := false
				for _, a := range p.Archives {
					_, err := hex.DecodeString(a.Checksum)
					if err != nil || (len(a.Checksum) != 64 && len(a.Checksum) != 128) || a.Size <= 0 || !strings.HasPrefix(a.URL, "https://") || a.Source == "" || a.Target == "" {
						t.Fatalf("invalid pin for %s/%s %s: %s", system, arch, name, a.URL)
					}
					if strings.Contains(a.URL, version) && (name != "claude" || a.Target+"/claude" == p.Entry) {
						found = true
					}
				}
				if !found || p.Entry == "" {
					t.Fatalf("missing %s %s for %s/%s", name, version, system, arch)
				}
			}
		}
	}
}

var install = flag.String("install", "", "install real provider programs for the adapter contract tests")

func TestProgramVersions(t *testing.T) {
	if *install == "" {
		t.Skip("run make contract")
	}
	programs, err := provider.ProgramsFor(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(*install, "runtimes")
	bin := filepath.Join(*install, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	link := func(src, dest string) {
		if _, err := os.Readlink(dest); err == nil {
			if err = os.Remove(dest); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(src, dest); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"node", "codex", "antigravity", "claude"} {
		p := programs[name]
		if err := p.Ensure(t.Context(), root, nil); err != nil {
			t.Fatal(name, err)
		}
		file := filepath.Join(p.Dir(root), p.Entry)
		cmd := exec.CommandContext(t.Context(), file, "--version")
		cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "DISABLE_AUTOUPDATER=1", "AGY_CLI_DISABLE_AUTO_UPDATE=true"}
		data, err := cmd.Output()
		if err != nil {
			t.Fatal(name, err)
		}
		version := strings.TrimSpace(string(data))
		want := map[string]string{"node": "v" + nodeVersion(t), "codex": "codex-cli " + provider.CodexVersion, "antigravity": provider.AntigravityVersion}[name]
		// The native Claude Code version differs from the Agent SDK version.
		if name == "claude" {
			if !strings.HasSuffix(version, " (Claude Code)") {
				t.Fatal("missing Claude Code version")
			}
			for _, script := range []string{"host.mjs", "models.mjs"} {
				data, err := fs.ReadFile(claude.Files(), script)
				if err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(filepath.Join(*install, script), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			link(filepath.Join(p.Dir(root), "node_modules"), filepath.Join(*install, "node_modules"))
		} else if version != want {
			t.Fatal(name, "wrong version")
		}
		link(file, filepath.Join(bin, filepath.Base(file)))
		t.Log(name, version)
	}
}
