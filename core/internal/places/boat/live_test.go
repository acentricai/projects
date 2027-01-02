package boat

import (
	"context"
	"crypto/rand"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/places"
)

// Only the explicit live-test variable opts into a paid allocation. Never
// reuse the server's BOAT_API_KEY in an ordinary test run.
func TestLiveBoatPower(t *testing.T) {
	key := strings.TrimSpace(os.Getenv("PROJECTS_TEST_BOAT_KEY"))
	if key == "" {
		t.Skip("requires PROJECTS_TEST_BOAT_KEY")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Minute)
	defer cancel()
	b := New(key)
	_, err := b.Check(ctx)
	check(t, err)
	r := places.Ref{Key: rand.Text(), Asked: time.Now()}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		for {
			err := b.Delete(cleanup, r)
			if err == nil {
				return
			}
			select {
			case <-cleanup.Done():
				t.Errorf("Boat cleanup failed for %s: %v", r.ID, err)
				return
			case <-time.After(3 * time.Second):
			}
		}
	})
	r.ID, err = b.Create(ctx, r, places.Options{Size: "small"})
	check(t, err)
	check(t, b.KeepAwake(ctx, r, 2*time.Minute, true))
	// Use a file on the sandbox disk, not a process or in-memory filesystem.
	command := func(script string) {
		var result struct{ ExitCode *int }
		check(t, b.call(ctx, "POST", "/"+r.ID+"/commands", map[string]any{"command": script, "timeoutSeconds": 30}, &result))
		if result.ExitCode == nil || *result.ExitCode != 0 {
			t.Fatal("disk check failed")
		}
	}
	command(`echo retained > "$HOME/.restart-test"`)
	step := ""
	for {
		next, err := b.Restart(ctx, r, step)
		check(t, err)
		if next == "" {
			break
		}
		if step == next {
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(3 * time.Second):
			}
		}
		step = next
	}
	command(`grep -qx retained "$HOME/.restart-test"`)
	check(t, b.KeepAwake(ctx, r, 2*time.Minute, true))
	st, err := b.State(ctx, r)
	check(t, err)
	if st != places.Awake {
		t.Fatal("sandbox did not resume")
	}
}
