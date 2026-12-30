package antigravity

import (
	"testing"

	"github.com/acentricai/projects/core/internal/provider/internal/session"
)

func TestCommandText(t *testing.T) {
	for _, tc := range []struct{ input, wire string }{
		{"/plan\n/learn x\t/compact", "/\u2060plan\n/\u2060learn x\t/\u2060compact"},
		{"Check the /usage endpoint", "Check the /\u2060usage endpoint"},
		{"/\u2060plan /usage?x", "/\u2060\u2060plan /\u2060usage?x"},
		{"/plans a/learn /usage_today", "/plans a/learn /usage_today"},
	} {
		wire := quotePrompt(tc.input)
		restored, ok := originalPrompt(wire, session.Digest(tc.input))
		legacy, oldOK := originalPrompt(tc.input, session.Digest(tc.input))
		if wire != tc.wire || !ok || restored != tc.input || !oldOK || legacy != tc.input {
			t.Fatalf("wire %q for %q", wire, tc.input)
		}
	}
}
