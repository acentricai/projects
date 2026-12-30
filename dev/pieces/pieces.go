// Package pieces reads docs/pieces, where every part of the work has a file with
// its paths and its entries of docs/inventory.md.
package pieces

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type Piece struct {
	Name          string
	Paths, Except []string
	Inventory     []string // Such as "HTTP-01".
}

// Every piece may change these, because adding a route or a test touches them.
func shared(name string) []string {
	return []string{
		"docs/pieces/" + name + ".md", "test/" + name + "*_test.go",
		"core/api/routes.go", "core/api/testdata/browser-routes.txt", "web/src/api/generated.ts",
	}
}

var (
	pathLine = regexp.MustCompile("(?m)^- (except )?`([^`]+)`$")
	entry    = regexp.MustCompile(`\b([A-Z]+)-(\d+)(?: to (\d+))?\b`)
	quoted   = regexp.MustCompile("`([^`]+)`")
	outside  = regexp.MustCompile(`(?im)^[-* ]*outside:(.*)$`)
)

// Load reads every piece in dir.
func Load(dir string) (map[string]Piece, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.md"))
	if err != nil {
		return nil, err
	}
	all := map[string]Piece{}
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".md")
		if name == "README" {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		p := Piece{Name: name}
		paths, okPaths := section(string(data), "Paths")
		inventory, okInventory := section(string(data), "Inventory")
		if !okPaths || !okInventory {
			return nil, fmt.Errorf("%s needs the sections Paths and Inventory", file)
		}
		for _, m := range pathLine.FindAllStringSubmatch(paths, -1) {
			if _, err := path.Match(m[2], ""); err != nil {
				return nil, fmt.Errorf("%s: %s: %w", file, m[2], err)
			}
			if m[1] != "" {
				p.Except = append(p.Except, m[2])
			} else {
				p.Paths = append(p.Paths, m[2])
			}
		}
		for _, m := range entry.FindAllStringSubmatch(inventory, -1) {
			first, _ := strconv.Atoi(m[2])
			last := first
			if m[3] != "" {
				last, _ = strconv.Atoi(m[3])
			}
			for i := first; i <= last; i++ {
				p.Inventory = append(p.Inventory, fmt.Sprintf("%s-%02d", m[1], i))
			}
		}
		all[name] = p
	}
	return all, nil
}

func section(text, name string) (string, bool) {
	_, text, ok := strings.Cut(text, "\n## "+name+"\n")
	text, _, _ = strings.Cut(text, "\n## ")
	return text, ok
}

// matches says whether a pattern covers a file. "a/" covers everything below a,
// "./" everything, and "*" stands for any part of one name.
func matches(pattern, file string) bool {
	if pattern == "./" {
		return true
	}
	if strings.HasSuffix(pattern, "/") {
		return strings.HasPrefix(file, pattern)
	}
	ok, _ := path.Match(pattern, file)
	return ok
}

func covered(patterns []string, file string) bool {
	for _, p := range patterns {
		if matches(p, file) {
			return true
		}
	}
	return false
}

// Outside returns the changed files that neither belong to the piece nor are
// declared in the text of the pull request, in lines such as
//
//	Outside: `go.mod` because the adapter needs a WebSocket library.
func (p Piece) Outside(changed []string, text string) (out []string) {
	var declared []string
	for _, line := range outside.FindAllStringSubmatch(text, -1) {
		for _, m := range quoted.FindAllStringSubmatch(line[1], -1) {
			declared = append(declared, m[1])
		}
	}
	for _, file := range changed {
		own := covered(p.Paths, file) && !covered(p.Except, file)
		if !own && !covered(shared(p.Name), file) && !covered(declared, file) {
			out = append(out, file)
		}
	}
	return out
}
