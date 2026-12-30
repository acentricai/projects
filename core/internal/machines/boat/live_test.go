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
	check(t, b.call(ctx, "POST", "/"+id+"/stop", nil, nil))
	for {
		st, err := b.Inspect(ctx, id, token)
		check(t, err)
		if st.State == "asleep" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(3 * time.Second):
		}
	}
	check(t, b.Maintain(ctx, id, token, true, 0))
	st, err := b.Inspect(ctx, id, token)
	check(t, err)
	if st.State != "awake" {
		t.Fatal("sandbox did not resume")
	}
}
