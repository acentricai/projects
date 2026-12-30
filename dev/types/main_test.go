package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/api"
)

func TestGeneratedFileIsCurrent(t *testing.T) {
	want, err := generate("../../core/api", api.Routes)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile("../../" + target); err != nil || string(got) != want {
		t.Fatal(target, "is out of date. Run make types.", err)
	}
}

func from(t *testing.T, source string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x.go"), []byte("package api\n"+source), 0600); err != nil {
		t.Fatal(err)
	}
	return generate(dir, []api.Route{
		{Method: "POST", Path: "/v1/x", For: api.Browser, Key: true, Request: api.Status{}, Response: []api.Change{}},
		{Method: "GET", Path: "/v1/secret", For: api.Operator, Response: []api.HostStatus{}},
	})
}

func TestGenerate(t *testing.T) {
	got, err := from(t, `
// Color of a thing.
type Color string
const (
	Red Color = "red"
	Blue Color = "blue"
	other = "x"
)
type Name string
type Thing struct {
	Color Color `+"`json:\"color\"`"+` // What it looks like.
	Count int64 `+"`json:\"count\"`"+`
	At time.Time `+"`json:\"at,omitzero\"`"+`
	Owner *Name `+"`json:\"owner\"`"+`
	Parent *Thing `+"`json:\"parent,omitempty\"`"+`
	Members []id.Member `+"`json:\"members\"`"+`
	Maybe []*int `+"`json:\"maybe\"`"+`
	More map[string][]Color `+"`json:\"more\"`"+`
	Even map[id.Account]map[string]Thing `+"`json:\"even\"`"+`
	Data json.RawMessage `+"`json:\"data\"`"+`
	Hidden string `+"`json:\"-\"`"+`
}
type Upload struct{}
type Change struct {
	Kind Kind `+"`json:\"kind\"`"+`
	Secret string `+"`json:\"secret\"`"+`
	Other id.Secret `+"`json:\"other\"`"+`
	Hidden *Secret `+"`json:\"-\"`"+`
}
type Kind string
type HostStatus struct {
	Kind Kind `+"`json:\"kind\"`"+`
	Secret *Secret `+"`json:\"secret\"`"+`
}
type Secret struct{}`)
	if err != nil {
		t.Fatal(err)
	}
	want := `
export interface Change {
  kind: Kind;
  secret: string;
  other: string;
}

/** Color of a thing. */
export type Color = "red" | "blue";

export type Kind = string;

export type Name = string;

export interface Thing {
  /** What it looks like. */
  color: Color;
  count: number;
  at?: string;
  owner: Name | null;
  parent?: Thing;
  members: string[];
  maybe: (number | null)[];
  more: Record<string, Color[]>;
  even: Record<string, Record<string, Thing>>;
  data: unknown;
}

export type Upload = Blob;

/** Every route that a browser may call. */
export interface Routes {
  "POST /v1/x": { key: true; request: Status; response: Change[] };
}
`
	if _, got, _ := strings.Cut(got, "\n"); got != want {
		t.Fatal(got)
	}
	for _, bad := range []string{
		"type A struct { B int }",
		"type A struct { B int `json:\",omitempty\"` }",
		"type A struct { B }",
		"type A struct { B Unknown `json:\"b\"` }",
		"type A struct { B time.Duration `json:\"b\"` }",
		"type A struct { B map[int]string `json:\"b\"` }",
	} {
		if got, err := from(t, bad); err == nil {
			t.Errorf("accepted %s\n%s", bad, got)
		}
	}
}
