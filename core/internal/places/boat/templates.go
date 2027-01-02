package boat

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/acentricai/projects/internal/link"
)

type SavedSnapshot struct {
	Name            string
	Status          string
	SourceSandboxID string
	SnapshotID      string
}

var snapshotName = regexp.MustCompile("^[a-z0-9][a-z0-9-]{0,62}$")

func (b *Client) snapshots(ctx context.Context, method, path string, body, reply any) error {
	return b.request(ctx, strings.TrimSuffix(b.base, "/sandboxes")+"/saved-snapshots", method, path, body, reply)
}

func (b *Client) Snapshot(ctx context.Context, name string) (SavedSnapshot, error) {
	var result struct{ Snapshot SavedSnapshot }
	if !snapshotName.MatchString(name) {
		return SavedSnapshot{}, link.ErrInvalid
	}
	err := b.snapshots(ctx, http.MethodGet, "/"+name, nil, &result)
	if err == nil && (result.Snapshot.Name != name || result.Snapshot.Status == "") {
		err = link.ErrUnavailable
	}
	return result.Snapshot, err
}

func (b *Client) SaveSnapshot(ctx context.Context, name, id, token string) error {
	if !snapshotName.MatchString(name) {
		return link.ErrInvalid
	}
	if err := b.owned(ctx, id, token); err != nil {
		return err
	}
	return b.snapshots(ctx, http.MethodPost, "", map[string]any{"name": name, "sandboxId": id, "exact": true}, nil)
}

func (b *Client) DeleteSnapshot(ctx context.Context, name string) error {
	if !snapshotName.MatchString(name) {
		return link.ErrInvalid
	}
	err := b.snapshots(ctx, http.MethodDelete, "/"+name, nil, nil)
	if errors.Is(err, link.ErrNotFound) {
		return nil
	}
	return err
}

// BuildFailure is safe for the project log; never surface raw transport errors.
type BuildFailure struct{ ExitCode int }

func (f BuildFailure) Error() string {
	return fmt.Sprintf("Build script exited with status %d", f.ExitCode)
}

// RunBuild uses a bare sandbox. Neither a Host nor a Core identity is
// installed. Boat excludes command stdin and env from command history.
// The bounded output callback gets the latest tail, never the environment.
func (b *Client) RunBuild(ctx context.Context, id, token, script string, env map[string]string, output func(string) error) error {
	if err := b.maintain(ctx, id, token, true, boatLeaseSeconds); err != nil {
		return err
	}
	var start struct{ ProcessID int }
	path := "/" + id + "/commands"
	// Boat supplies stdin as a socket. Read it once into a private file
	// outside the snapshot so commands cannot consume subsequent script lines.
	const command = `set -e
script=$(mktemp /tmp/project-build.XXXXXXXX)
trap 'rm -f "$script"' EXIT
cat > "$script"
bash -eo pipefail "$script" </dev/null`
	body := map[string]any{"command": command, "stdin": script + "\n", "env": env, "detached": true}
	if err := b.call(ctx, "POST", path, body, &start); err != nil {
		return err
	}
	if start.ProcessID < 1 {
		return link.ErrUnavailable
	}
	path += fmt.Sprintf("/%d?tailBytes=32768", start.ProcessID)
	renew := time.Now().Add(45 * time.Second)
	for {
		if time.Now().After(renew) {
			if err := b.maintain(ctx, id, token, true, boatLeaseSeconds); err != nil {
				return err
			}
			renew = time.Now().Add(45 * time.Second)
		}
		var result struct {
			Status, Stdout, Stderr string
			ExitCode               *int
		}
		if err := b.call(ctx, "GET", path, nil, &result); err != nil {
			return err
		}
		logs := result.Stdout + result.Stderr
		for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
			if secret := env[name]; secret != "" {
				logs = strings.ReplaceAll(logs, secret, "[redacted]")
			}
		}
		if err := output(logs); err != nil {
			return err
		}
		switch result.Status {
		case "exited":
			if result.ExitCode == nil {
				return link.ErrUnavailable
			}
			if *result.ExitCode != 0 {
				return BuildFailure{*result.ExitCode}
			}
			// Keep compute available for the asynchronous save.
			return b.maintain(ctx, id, token, false, idleSeconds)
		case "running":
		default:
			return errors.New("Boat lost the build process")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}
