package main

import (
	"strings"
	"testing"
)

func TestListensOnLoopbackOnly(t *testing.T) {
	for _, listen := range []string{"", "localhost:8788", ":8788", "0.0.0.0:8788", "192.0.2.1:8788", "[::]:8788", "127.0.0.1"} {
		if err := run(t.Context(), config{listen: listen}); err == nil || !strings.Contains(err.Error(), "-listen") {
			t.Errorf("%q: %v", listen, err)
		}
	}
	for _, listen := range []string{"127.0.0.1:8788", "[::1]:8788"} {
		if err := run(t.Context(), config{listen: listen}); err == nil || !strings.Contains(err.Error(), "-state") {
			t.Errorf("%q: %v", listen, err)
		}
	}
}
