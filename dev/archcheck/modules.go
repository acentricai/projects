package archcheck

import (
	"slices"
	"strings"
)

// module says which other modules a module may import. This is the table in
// section 3 of docs/architecture.md. Changing it is a change of the architecture. What
// nobody uses is removed.
//
// Every module may use id, fault and problem. Subpackages, such as
// provider/codex, must be named. "*" is every
// module below tools and api, but no subpackage and not gateway, which is beside them.
type module struct{ uses string }

var modules = map[string]module{
	"problem": {},
	"fault":   {},
	"id":      {},

	"store":       {},
	"events":      {"store"},
	"provider":    {"internal/runtimes"},
	"accounts":    {"store events provider provider/codex provider/claude provider/antigravity internal/runtimes"},
	"hosts":       {"store link internal/release"},
	"places":      {"store link hosts"},
	"machines":    {"store events link hosts places"},
	"commands":    {"store link machines"},
	"team":        {"store events accounts"},
	"loop":        {"store events provider accounts team"},
	"messages":    {"store events link team loop machines"},
	"resources":   {"store events team"},
	"network":     {"store link machines commands"},
	"automations": {"store events team messages commands"},
	"github":      {"store events link"},
	"gateway":     {"store core/api"},

	"workflows": {"store events accounts hosts places machines commands commands/bash team loop messages resources network automations"},
	"tools":     {"* commands/bash link"},
	"api":       {"* link core/api"},
	"app":       {"* tools api gateway gateway/server commands/bash core/api places/boat places/personal"},
}

func (m module) mayUse(name string) bool {
	switch name {
	case "id", "fault", "problem":
		return true
	}
	uses := strings.Fields(m.uses)
	if slices.Contains(uses, name) {
		return true
	}
	_, known := modules[name]
	return known && slices.Contains(uses, "*") && !slices.Contains([]string{"tools", "api", "app", "gateway"}, name)
}

// programs says what the other parts of the repository may import from it. A
// name covers everything below it, and every part may use itself.
var programs = []struct{ part, uses string }{
	{"core/api", "core/internal/id"},
	{"core/cmd/core", "core/internal/app"},
	{"core/cmd/core-dev", "core/internal"},
	{"host", "internal/link"},
	{"internal/link", ""},
	{"internal/runtimes", ""},
	{"internal/release", "internal/runtimes"},
	{"internal/launcher", "internal/release"}, // Only its stand-in.
	{"launcher", "internal/launcher internal/release internal/runtimes"},
	{"test", "core/api internal/link"},
	{"dev", "core/api"},
}

// Only tests and core-dev may import these, and packages whose name ends in "test".
var testOnly = []string{"provider/scripted"}

// The adapters share the tests in this package. It stops the process at points of
// package fault, which other modules do in their _test.go files.
const contractSuite = "core/internal/provider/internal/adaptertest"
