package problem

import (
	"errors"
	"fmt"
	"testing"
)

func TestKind(t *testing.T) {
	err := fmt.Errorf("adding a member: %w", NotFound.Errorf("there is no account %s", "a-1"))
	if k, ok := Of(err); !ok || k != NotFound || !errors.Is(err, NotFound) || errors.Is(err, Denied) {
		t.Fatal(k, ok)
	}
	if err.Error() != "adding a member: there is no account a-1" {
		t.Fatal(err)
	}
	if _, ok := Of(errors.New("disk failure")); ok {
		t.Fatal("an unexpected error has a kind")
	}
}
