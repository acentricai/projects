package boat

import (
	"context"
	"crypto/rand"
	"os"
	"strings"
	"testing"
	"time"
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
	_, err := b.Verify(ctx, key)
	check(t, err)
	token, started := rand.Text(), time.Now()
	var id string
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		for {
			err := b.Delete(cleanup, id, token, started)
			if err == nil {
				return
			}
			select {
			case <-cleanup.Done():
				t.Errorf("Boat cleanup failed for %s: %v", id, err)
				return
			case <-time.After(3 * time.Second):
			}
		}
	})
	id, err = b.Allocate(ctx, token, Options{Size: "small"}, started)
	check(t, err)
	check(t, b.Maintain(ctx, id, token, true, 0))
	// Use a file on the sandbox disk, not a process or in-memory filesystem.
	command := func(script string) {
		var result struct{ ExitCode *int }
		check(t, b.call(ctx, "POST", "/"+id+"/commands", map[string]any{"command": script, "timeoutSeconds": 30}, &result))
		if result.ExitCode == nil || *result.ExitCode != 0 {
			t.Fatal("disk check failed")
		}
	}
	command(`echo retained > "$HOME/.restart-test"`)
	op, err := b.Stop(ctx, id, token)
	check(t, err)
	for {
		st, err := b.Inspect(ctx, id, token)
		check(t, err)
		if st.State == "asleep" && st.Stop.ID == op.ID && st.Stop.Status == "completed" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(3 * time.Second):
		}
	}
	fresh, err := b.FreshResume(ctx, id, token)
	check(t, err)
	if !fresh {
		t.Fatal("Boat did not confirm a fresh start")
	}
	for {
		st, err := b.Inspect(ctx, id, token)
		check(t, err)
		if st.State == "awake" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(3 * time.Second):
		}
	}
	command(`grep -qx retained "$HOME/.restart-test"`)
	check(t, b.Maintain(ctx, id, token, true, 0))
	st, err := b.Inspect(ctx, id, token)
	check(t, err)
	if st.State != "awake" {
		t.Fatal("sandbox did not resume")
	}
}
