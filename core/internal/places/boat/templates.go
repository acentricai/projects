package boat

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/internal/link"
)

var _ places.Templates = (*Client)(nil)

var snapshotName = regexp.MustCompile("^[a-z0-9][a-z0-9-]{0,62}$")

type snapshot struct {
	Name, Status, SourceSandboxID, SnapshotID string
}

func (b *Client) snapshots(ctx context.Context, method, path string, body, reply any) error {
	return b.request(ctx, strings.TrimSuffix(b.base, "/sandboxes")+"/saved-snapshots", method, path, body, reply)
}

func (b *Client) snapshot(ctx context.Context, name string) (snapshot, error) {
	var result struct{ Snapshot snapshot }
	if !snapshotName.MatchString(name) {
		return snapshot{}, problem.Invalid
	}
	if err := b.snapshots(ctx, http.MethodGet, "/"+name, nil, &result); err != nil {
		return snapshot{}, placeError(err)
	}
	if result.Snapshot.Name != name || result.Snapshot.Status == "" {
		return snapshot{}, problem.Unavailable
	}
	return result.Snapshot, nil
}

// A name belongs to one build. Boat reports the source sandbox even during
// a save, so a lost reply doesn't require a second POST or a second build.
func (b *Client) Save(ctx context.Context, r places.Ref, name string) error {
	if !snapshotName.MatchString(name) {
		return problem.Invalid
	}
	if err := b.owned(ctx, r.ID, r.Key); err != nil {
		return placeError(err)
	}
	prev, err := b.snapshot(ctx, name)
	if err == nil {
		if prev.SourceSandboxID != r.ID {
			return problem.Conflict
		}
		return nil
	}
	if !errors.Is(err, problem.NotFound) {
		return err
	}
	body := map[string]any{"name": name, "sandboxId": r.ID, "exact": true}
	return placeError(b.snapshots(ctx, http.MethodPost, "", body, nil))
}

func (b *Client) Saved(ctx context.Context, name string) (places.Progress, error) {
	snap, err := b.snapshot(ctx, name)
	if err != nil {
		return "", err
	}
	switch snap.Status {
	case "saving":
		return places.Saving, nil
	case "ready":
		if snap.SnapshotID != "" {
			return places.Saved, nil
		}
	case "failed":
		return places.Failed, nil
	}
	return "", problem.Unavailable
}

func (b *Client) Forget(ctx context.Context, name string) error {
	if !snapshotName.MatchString(name) {
		return problem.Invalid
	}
	err := b.snapshots(ctx, http.MethodDelete, "/"+name, nil, nil)
	if errors.Is(err, link.ErrNotFound) {
		return nil
	}
	return placeError(err)
}

// Replace longer values first when one secret is a prefix of another.
func redactions(env map[string]string) *strings.Replacer {
	var values []string
	for _, v := range env {
		if v != "" {
			values = append(values, v)
		}
	}
	slices.SortFunc(values, func(a, b string) int { return len(b) - len(a) })
	var pairs []string
	for _, v := range values {
		pairs = append(pairs, v, "[redacted]")
	}
	return strings.NewReplacer(pairs...)
}

// Run uses a bare sandbox. Neither a Host nor a Core identity is installed.
// Boat excludes command stdin and env from command history.
func (b *Client) Run(ctx context.Context, r places.Ref, script string, env map[string]string, output func(string) error) error {
	const lease = boatLeaseSeconds * time.Second
	if err := b.KeepAwake(ctx, r, lease, true); err != nil {
		return err
	}
	var start struct{ ProcessID int }
	path := "/" + r.ID + "/commands"
	// Boat supplies stdin as a socket. Read it once into a private file
	// outside the snapshot so commands cannot consume subsequent script lines.
	const command = `set -e
script=$(mktemp /tmp/project-build.XXXXXXXX)
trap 'rm -f "$script"' EXIT
cat > "$script"
bash -eo pipefail "$script" </dev/null`
	body := map[string]any{"command": command, "stdin": script + "\n", "env": env, "detached": true}
	if err := b.call(ctx, "POST", path, body, &start); err != nil {
		return placeError(err)
	}
	if start.ProcessID < 1 {
		return problem.Unavailable
	}
	path += fmt.Sprintf("/%d?tailBytes=32768", start.ProcessID)
	redact := redactions(env)
	renew := time.Now().Add(45 * time.Second)
	for {
		if time.Now().After(renew) {
			if err := b.KeepAwake(ctx, r, lease, true); err != nil {
				return err
			}
			renew = time.Now().Add(45 * time.Second)
		}
		var result struct {
			Status, Stdout, Stderr string
			ExitCode               *int
		}
		if err := b.call(ctx, "GET", path, nil, &result); err != nil {
			return placeError(err)
		}
		if err := output(redact.Replace(result.Stdout + result.Stderr)); err != nil {
			return err
		}
		switch result.Status {
		case "exited":
			if result.ExitCode == nil {
				return problem.Unavailable
			}
			if *result.ExitCode != 0 {
				return places.ExitError{Code: *result.ExitCode}
			}
			// Keep compute available for the asynchronous save.
			return b.KeepAwake(ctx, r, idleSeconds*time.Second, false)
		case "running":
		default:
			return problem.Unavailable
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}
