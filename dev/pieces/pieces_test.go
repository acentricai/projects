package pieces

import (
	"os"
	"regexp"
	"slices"
	"testing"
)

// Every entry of the inventory belongs to exactly one piece.
func TestInventoryIsCovered(t *testing.T) {
	all, err := Load("../../docs/pieces")
	if err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile("../../docs/inventory.md")
	if err != nil {
		t.Fatal(err)
	}
	owner := map[string]string{}
	for _, m := range regexp.MustCompile(`(?m)^- \*\*([A-Z]+-\d+)\*\*`).FindAllSubmatch(text, -1) {
		owner[string(m[1])] = ""
	}
	if len(owner) != 448 {
		t.Errorf("the inventory has %d entries", len(owner))
	}
	for _, p := range all {
		for _, e := range p.Inventory {
			switch other, known := owner[e]; {
			case !known:
				t.Errorf("%s: %s is not in the inventory", p.Name, e)
			case other != "":
				t.Errorf("%s belongs to %s and %s", e, other, p.Name)
			}
			owner[e] = p.Name
		}
	}
	for e, name := range owner {
		if name == "" {
			t.Errorf("%s belongs to no piece", e)
		}
	}
}

func TestEveryPieceHasPaths(t *testing.T) {
	all, err := Load("../../docs/pieces")
	if err != nil {
		t.Fatal(err)
	}
	for name, p := range all {
		if len(p.Paths) == 0 && name != "dropped" {
			t.Errorf("%s has no paths", name)
		}
	}
}

func TestOutside(t *testing.T) {
	p := Piece{Name: "provider", Paths: []string{"core/internal/provider/", "core/internal/api/accounts*.go"}, Except: []string{"core/internal/provider/codex/"}}
	changed := []string{
		"core/internal/provider/claude/host.mjs", "core/internal/provider/codex/turn.go", "core/internal/api/accounts_test.go",
		"core/internal/api/server.go", "core/api/routes.go", "docs/pieces/provider.md", "docs/pieces/loop.md", "test/provider_test.go", "test/system_test.go", "go.mod", "go.sum",
	}
	for text, want := range map[string][]string{
		"": {"core/internal/provider/codex/turn.go", "core/internal/api/server.go", "docs/pieces/loop.md", "test/system_test.go", "go.mod", "go.sum"},
		"Adds Claude.\n\nOutside: `go.mod` and `go.sum` because of a library.\n- Outside: `core/internal/provider/codex/`, `docs/`, `test/system_test.go`, `core/internal/api/server.go`": nil,
		"I also changed `go.mod`.\nOutside: `go.*`": {"core/internal/provider/codex/turn.go", "core/internal/api/server.go", "docs/pieces/loop.md", "test/system_test.go"},
	} {
		if got := p.Outside(changed, text); !slices.Equal(got, want) {
			t.Errorf("%q: %q", text, got)
		}
	}
	if got := (Piece{Paths: []string{"./"}}).Outside(changed, ""); got != nil {
		t.Error(got)
	}
}
