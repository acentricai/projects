package provider

import (
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/acentricai/projects/internal/runtimes"
)

//go:embed programs.json
var platforms []byte

//go:embed claude/package-lock.json
var sdkLock []byte

// npm's lock has the URL and checksum, but not the download size.
//
//go:embed sizes.json
var sdkSizes []byte

// ProgramsFor gives Core and the updater the same pins. Claude also needs Node, cached separately.
func ProgramsFor(system, arch string) (map[string]runtimes.Program, error) {
	var pins map[string]map[string]runtimes.Program
	if err := json.Unmarshal(platforms, &pins); err != nil {
		return nil, err
	}
	programs, ok := pins[system+"/"+arch]
	if !ok {
		return nil, fmt.Errorf("no provider programs for %s/%s", system, arch)
	}
	if arch == "amd64" {
		arch = "x64"
	}
	native := "node_modules/@anthropic-ai/claude-agent-sdk-" + system + "-" + arch
	claude := runtimes.Program{Entry: native + "/claude"}
	// Use the locked installation paths, including nested dependencies. The
	// only platform-specific optional packages are the native Claude binaries.
	var lock struct {
		Packages map[string]struct {
			Resolved, Integrity string
			OS, CPU             []string
		}
	}
	var sizes map[string]int64
	if err := json.Unmarshal(sdkLock, &lock); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(sdkSizes, &sizes); err != nil {
		return nil, err
	}
	for _, dir := range slices.Sorted(maps.Keys(lock.Packages)) {
		pkg := lock.Packages[dir]
		if dir == "" || (len(pkg.OS)+len(pkg.CPU) > 0 && dir != native) {
			continue
		}
		digest, ok := strings.CutPrefix(pkg.Integrity, "sha512-")
		sum, err := base64.StdEncoding.DecodeString(digest)
		if !ok || err != nil || len(sum) != 64 || sizes[dir] <= 0 || !strings.HasPrefix(pkg.Resolved, "https://registry.npmjs.org/") {
			return nil, fmt.Errorf("missing or invalid pin for %s", dir)
		}
		claude.Archives = append(claude.Archives, runtimes.Archive{URL: pkg.Resolved, Size: sizes[dir], Checksum: hex.EncodeToString(sum), Source: "package/", Target: dir})
	}
	programs["claude"] = claude
	return programs, nil
}
