// Package conformancetest makes the portable v1 vectors available to test
// binaries even when run outside the source checkout.
package conformancetest

import (
	"embed"
	"encoding/hex"
	"encoding/json"
	"testing"
)

//go:embed v1/*.json
var fixtures embed.FS

func Load[T any](t testing.TB, name string) T {
	t.Helper()
	data, err := fixtures.ReadFile("v1/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var v T
	if err = json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func Hex(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
