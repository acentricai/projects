//go:build darwin || linux

package remote

import (
	"testing"
	"time"
)

func TestBackoff(t *testing.T) {
	var b backoff
	limit := 500 * time.Millisecond
	for range 30 {
		if n := b.next(); n < limit/2 || n >= limit {
			t.Fatalf("delay %s outside [%s,%s)", n, limit/2, limit)
		}
		limit = min(2*limit, 30*time.Second)
	}

	b.resetIfStable(time.Now())
	if b.ceiling != maxBackoff {
		t.Fatal("short connection reset the retry delay")
	}
	b.resetIfStable(time.Now().Add(-stableConnection))
	if n := b.next(); n < initialBackoff/2 || n >= initialBackoff {
		t.Fatal("stable connection failed to reset retry delay", n)
	}
}
