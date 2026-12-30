package contextusage

import (
	"encoding/json"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
)

func TestOptionalCounters(t *testing.T) {
	for _, pair := range [][2]string{
		{"", "10"}, {"null", "10"}, {"-1", "10"}, {"2.5", "10"}, {`"7"`, "10"}, {"9223372036854775808", "10"},
		{"0", ""}, {"0", "null"}, {"0", "0"}, {"0", "-1"}, {"0", "true"},
	} {
		if c := Snapshot(provider.ContextSessionReported, json.RawMessage(pair[0]), json.RawMessage(pair[1]), nil); c != nil {
			t.Fatal(pair, c)
		}
	}
	for _, bad := range []string{"", "null", "0", "-1", "11", "1.2", `"9"`} {
		c := Snapshot(provider.ContextSessionEstimate, []byte("0"), []byte("10"), []byte(bad))
		if c == nil || c.UsedTokens != 0 || c.AutoCompactAt != nil {
			t.Fatal(bad, c)
		}
	}
	c := Snapshot(provider.ContextSessionEstimate, []byte("12"), []byte("10"), []byte("8"))
	if c == nil || c.UsedTokens != 12 || c.AutoCompactAt == nil || *c.AutoCompactAt != 8 {
		t.Fatal(c)
	}
	c.Basis = "unknown"
	if Valid(*c) {
		t.Fatal("accepted unknown basis")
	}
}
