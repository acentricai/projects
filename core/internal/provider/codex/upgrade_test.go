package codex

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
)

func TestUpgrade(t *testing.T) {
	for _, back := range []bool{false, true} {
		name := map[bool]string{false: "to this version", true: "back to the previous version"}[back]
		t.Run(name, func(t *testing.T) {
			var n atomic.Int32
			url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, in inference) {
				checkLookupOnly(t, in)
				i := int(n.Add(1))
				if i == 1 {
					emit(w, 100, call("one"))
					return
				}
				if i == 4 {
					history := fmt.Sprint(in.Input)
					for text, want := range map[string]bool{"input-before": true, "function_call_output": true, "answer-2": true, "input-after": true, "input-interrupted": false, "answer-3": false} {
						if strings.Contains(history, text) != want {
							t.Errorf("history has %q: %v, want %v", text, !want, want)
						}
					}
				}
				emit(w, 100+i, message(fmt.Sprintf("answer-%d", i)))
			})
			binary, version := previousCLI(t)
			opts := Options{Profile: provider.Profile{Home: t.TempDir()}}
			current := func() adaptertest.Provider { return openFixture(t, opts, url) }
			previous := func() adaptertest.Provider {
				defer func(v string) { cliVersion = v }(cliVersion)
				cliVersion = version
				opts := opts
				opts.BinaryPath = binary
				return openFixture(t, opts, url)
			}
			if back {
				adaptertest.Upgrade(t, current, previous, request("upgrade"))
			} else {
				adaptertest.Upgrade(t, previous, current, request("upgrade"))
			}
			if n.Load() != 4 {
				t.Fatal("unexpected model calls", n.Load())
			}
		})
	}
}

// previousCLI returns the release before this one.
func previousCLI(t *testing.T) (binary, version string) {
	t.Helper()
	needCLI(t)
	var pkg struct{ Dependencies map[string]string }
	data, err := os.ReadFile("testdata/previous/package.json")
	if err != nil || json.Unmarshal(data, &pkg) != nil {
		t.Fatal(err)
	}
	if version = pkg.Dependencies["@openai/codex"]; version == "" || version == provider.CodexVersion {
		t.Fatalf("testdata/previous has the version %q, which is not the previous one", version)
	}
	return "testdata/previous/node_modules/.bin/codex", version
}

// openAs opens the profile as this version, or as one with another configuration
// and catalog. Neither knows the files of the other.
func openAs(t *testing.T, home string, other bool) *profile {
	t.Helper()
	if other {
		defer func(f string, m []executionModel) { disabledFeatures, executionModels = f, m }(disabledFeatures, executionModels)
		disabledFeatures, executionModels = disabledFeatures+" another_feature", executionModels[1:]
	}
	p, err := acquire(home, "one", "openai")
	if err != nil {
		t.Fatal("locked out of the profile", err)
	}
	return p
}

// A version may bring another configuration or catalog. The profile follows it and
// keeps its sessions, for a new release and when Core goes back to the old one.
func TestProfileFollowsVersion(t *testing.T) {
	home := t.TempDir()
	key := digest([]byte("session"))
	var last policy
	for i, other := range []bool{false, true, false, true, true} {
		p := openAs(t, home, other)
		if i == 0 {
			if err := p.record(key, binding{Config: digest(nil), Thread: "thread"}); err != nil {
				t.Fatal(err)
			}
		}
		if err := p.verify(); err != nil || p.state.Previous != nil || p.lookup(key).Thread != "thread" {
			t.Fatal("wrong profile", p.state, err)
		}
		if i > 0 && i < 4 && (p.state.Policy.Config == last.Config || p.state.Policy.Catalog == last.Catalog) {
			t.Fatal("did not replace both files")
		}
		last = p.state.Policy
		// Nobody can replace files while a runtime has the profile.
		if _, err := acquire(home, "one", "openai"); !errors.Is(err, ErrProfileBusy) {
			t.Fatal("opened a profile in use", err)
		}
		if err := p.verify(); err != nil {
			t.Fatal("changed a profile in use", err)
		}
		if err := p.unlock(); err != nil {
			t.Fatal(err)
		}
	}
}

// Core dies while it replaces the files. Either version continues from there.
func TestProfileStoppedInstall(t *testing.T) {
	key := digest([]byte("session"))
	for point, replaced := range map[string]struct{ catalog, config bool }{
		"provider/checkpoint/before-publish": {},
		"provider/checkpoint/after-publish":  {},
		"provider/profile/between-files":     {catalog: true},
		"provider/profile/after-files":       {catalog: true, config: true},
	} {
		for name, other := range map[string]bool{"go on": true, "go back": false} {
			t.Run(filepath.Base(point)+" "+name, func(t *testing.T) {
				home := t.TempDir()
				p := openAs(t, home, false)
				if err := errors.Join(p.record(key, binding{Config: digest(nil), Thread: "thread"}), p.unlock()); err != nil {
					t.Fatal(err)
				}
				adaptertest.StopIn(t, home, point, func(home string) { openAs(t, home, true) })
				found, err := p.files()
				if err != nil || (found.Catalog != p.state.Policy.Catalog) != replaced.catalog || (found.Config != p.state.Policy.Config) != replaced.config {
					t.Fatal("stopped at another place", found, err)
				}
				p = openAs(t, home, other)
				defer p.unlock()
				if err := p.verify(); err != nil || p.state.Previous != nil || p.lookup(key).Thread != "thread" {
					t.Fatal("wrong profile", p.state, err)
				}
			})
		}
	}
}

func TestProfileRefusesForeignFiles(t *testing.T) {
	for _, file := range []string{"config.toml", ".core/models.json"} {
		for name, change := range map[string]func(string) error{
			"changed": func(path string) error { return os.WriteFile(path, []byte("changed"), 0600) },
			"removed": os.Remove,
			"link": func(path string) error {
				if err := os.Rename(path, path+".moved"); err != nil {
					return err
				}
				return os.Symlink(path+".moved", path)
			},
		} {
			t.Run(name+" "+filepath.Base(file), func(t *testing.T) {
				home := t.TempDir()
				p, err := acquire(home, "one", "openai")
				if err != nil {
					t.Fatal(err)
				}
				if err := errors.Join(change(filepath.Join(home, file)), p.unlock()); err != nil {
					t.Fatal(err)
				}
				before, _ := os.ReadFile(p.index)
				if p, err := acquire(home, "one", "openai"); !errors.Is(err, ErrIsolation) {
					if err == nil {
						p.unlock()
					}
					t.Fatal("accepted the file", err)
				}
				if after, _ := os.ReadFile(p.index); string(after) != string(before) {
					t.Fatal("changed the index")
				}
			})
		}
	}
}

// The version in these files would change their digests with every release.
func TestProfileDoesNotNameVersion(t *testing.T) {
	models, err := catalogJSON()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	p, err := acquire(home, "one", "openai")
	if err != nil {
		t.Fatal(err)
	}
	defer p.unlock()
	index, err := os.ReadFile(p.index)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"config": configuration(), "catalog": models, "index": index} {
		if strings.Contains(string(data), provider.CodexVersion) {
			t.Errorf("the %s names the version", name)
		}
	}
	var saved state
	if err := checkpoint.Decode(p.index, index, &saved); err != nil || saved.Policy == (policy{}) {
		t.Fatal(saved, err)
	}
}

func TestWrongBinary(t *testing.T) {
	binary, _ := previousCLI(t)
	p, err := New(t.Context(), Options{Profile: provider.Profile{AccountID: "test", Home: t.TempDir()}, BinaryPath: binary})
	if !errors.Is(err, ErrVersion) || p != nil {
		t.Fatal(p, err)
	}
}

func TestNewFailure(t *testing.T) {
	if p, err := New(t.Context(), Options{}); err == nil || p != nil {
		t.Fatal(p, err)
	}
}
