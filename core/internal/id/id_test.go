package id

import (
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/problem"
)

func TestParse(t *testing.T) {
	m := New[Member]()
	if got, err := Parse[Member](string(m)); err != nil || got != m {
		t.Fatal(got, err)
	}
	for _, bad := range []string{"", "mb-", string(New[Machine]()), string(m) + "a", string(m[:28]) + "/", "MB-" + string(m[3:])} {
		if _, err := Parse[Member](bad); !errors.Is(err, problem.Invalid) {
			t.Errorf("accepted %q", bad)
		}
	}
}
