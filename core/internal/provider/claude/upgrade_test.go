package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
)

func TestUpgrade(t *testing.T) {
	for _, back := range []bool{false, true} {
		name := map[bool]string{false: "to this version", true: "back to the previous version"}[back]
		t.Run(name, func(t *testing.T) {
			url, n := fixtureEndpoint(t, func(i int, r wire) string {
				if i == 1 {
					return lookup
				}
				if i == 4 {
					history := string(r.Messages)
					for text, want := range map[string]bool{"input-before": true, "toolu_1": true, "answer-2": true, "input-after": true, "input-interrupted": false, "answer-3": false} {
						if strings.Contains(history, text) != want {
							t.Errorf("history has %q: %v, want %v", text, !want, want)
						}
					}
				}
				return map[int]string{2: "answer-2", 3: "answer-3"}[i] + " done"
			})
			dir, version := previousSDK(t)
			home := t.TempDir()
			opts := Options{Profile: provider.Profile{Home: home, AccountID: "demo"}}
			current := func() adaptertest.Provider { return openFixture(t, opts, url) }
			previous := func() adaptertest.Provider {
				defer func(v string) { sdkVersion = v }(sdkVersion)
				sdkVersion = version
				opts := opts
				opts.SDKDir = dir
				return openFixture(t, opts, url)
			}
			if back {
				adaptertest.Upgrade(t, current, previous, example("upgrade", "x"))
			} else {
				adaptertest.Upgrade(t, previous, current, example("upgrade", "x"))
			}
			if n.Load() != 4 {
				t.Fatal("unexpected model calls", n.Load())
			}
		})
	}
}

// previousSDK returns a directory with our scripts and the release before this one.
func previousSDK(t *testing.T) (dir, version string) {
	t.Helper()
	installed, err := filepath.Abs("testdata/previous")
	if err != nil {
		t.Fatal(err)
	}
	var pkg struct{ Dependencies map[string]string }
	data, err := os.ReadFile(filepath.Join(installed, "package.json"))
	if err != nil || json.Unmarshal(data, &pkg) != nil {
		t.Fatal(err)
	}
	if version = pkg.Dependencies["@anthropic-ai/claude-agent-sdk"]; version == "" || version == provider.ClaudeVersion {
		t.Fatalf("testdata/previous has the version %q, which is not the previous one", version)
	}
	dir = t.TempDir()
	if err := os.CopyFS(dir, Files()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(installed, "node_modules"), filepath.Join(dir, "node_modules")); err != nil {
		t.Fatal(err)
	}
	return dir, version
}
