package antigravity

import (
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
)

// The scripted ACP peer persists this prefix and a separate interrupted tail.
// A real signed-in CLI is still needed to check Google's transcript format.
const upgradePrefix = "input-before t1 t2 answer "
const previousVersion = "1.6.2"

func TestUpgrade(t *testing.T) {
	for _, versions := range [][2]string{{previousVersion, provider.AntigravityVersion}, {provider.AntigravityVersion, previousVersion}} {
		t.Run(versions[0]+"-to-"+versions[1], func(t *testing.T) {
			profile := provider.Profile{Home: t.TempDir(), AccountID: "demo"}
			start := func(version string) func() adaptertest.Provider {
				script := versionScript(t, t.TempDir(), version, version)
				return func() adaptertest.Provider {
					return openVersion(t, Options{Profile: profile, BinaryPath: script}, version)
				}
			}
			adaptertest.Upgrade(t, start(versions[0]), start(versions[1]), fixtureRequest("run"))
		})
	}
}

func TestVersionMismatch(t *testing.T) {
	ctx := t.Context()
	opts := Options{Profile: provider.Profile{Home: t.TempDir(), AccountID: "demo"}, BinaryPath: versionScript(t, t.TempDir(), previousVersion, provider.AntigravityVersion)}
	if _, err := New(ctx, opts); !errors.Is(err, ErrVersion) {
		t.Fatal("wrong CLI", err)
	}
	opts.BinaryPath = versionScript(t, t.TempDir(), provider.AntigravityVersion, previousVersion)
	p := openFixture(t, opts)
	if _, err := p.Run(ctx, fixtureRequest("run"), provider.Handlers{OnToolCall: adaptertest.Lookup}); !errors.Is(err, ErrVersion) || errors.Is(err, provider.ErrSessionLost) {
		t.Fatal("wrong ACP", err)
	}
}
