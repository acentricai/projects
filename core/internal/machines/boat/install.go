package boat

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"time"

	"github.com/acentricai/projects/internal/link"
)

// Failure preserves the public error. Only these allowlisted fields are
// suitable for diagnostics: Boat responses can contain private routes and
// arbitrary sandbox output, including the Host registration.
type Failure struct {
	cause         error
	Kind, Excerpt string
	HTTP          int
	Exit          *int
}

func (f *Failure) Error() string { return f.cause.Error() }
func (f *Failure) Unwrap() error { return f.cause }

// Excerpt returns only a fixed phrase, never provider or command text.
func Excerpt(output string) string {
	for _, phrase := range []string{
		"stdin_too_large", "invalid_stdin", "payload_too_large", "request_too_large", "body_too_large", "stdin",
		"Permission denied", "No space left on device", "Read-only file system", "No such file or directory",
		"command not found", "not been booted with systemd", "Failed to connect to bus", "not in gzip format",
		"installation in progress", "already connected to another Core", "install root must belong to the service user",
	} {
		if strings.Contains(output, phrase) {
			return phrase
		}
	}
	return ""
}

// Boat accepts at most 5 MB of text on stdin. Three MiB raw leaves room
// for the base64 expansion, the command and JSON framing.
const chunkSize = 3 << 20

func (b *Client) installCommand(ctx context.Context, id, token, script string, stdin []byte) ([]byte, error) {
	if len(stdin) == 0 {
		return b.exec(ctx, id, token, script, nil)
	}
	shell := "/bin/sh -c '" + strings.ReplaceAll(script, "'", "'\\''") + "'"
	if len(stdin) <= chunkSize {
		return b.exec(ctx, id, token, "base64 -d | "+shell, stdin)
	}
	// Each attempt owns a private file. The installer checks the complete
	// archive against its expected digest before extracting anything.
	dir := "/tmp/projects-host-" + rand.Text()
	file := dir + "/payload"
	cleanup := "rm -f " + file + "; rmdir " + dir
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_, _ = b.exec(cleanupCtx, id, token, cleanup, nil)
	}()
	command := "set -eu; umask 077; mkdir " + dir + "; base64 -d >" + file
	for len(stdin) > chunkSize {
		if _, err := b.exec(ctx, id, token, command, stdin[:chunkSize]); err != nil {
			return nil, err
		}
		stdin = stdin[chunkSize:]
		command = "set -eu; base64 -d >>" + file
	}
	return b.exec(ctx, id, token, command+"; "+shell+" <"+file, stdin)
}

func (b *Client) exec(ctx context.Context, id, token, command string, stdin []byte) ([]byte, error) {
	if err := b.owned(ctx, id, token); err != nil {
		return nil, err
	}
	body := map[string]any{"command": command, "timeoutSeconds": 90}
	if len(stdin) > 0 {
		body["stdin"] = base64.StdEncoding.EncodeToString(stdin)
	}
	var result struct {
		ExitCode            *int
		Stdout, Stderr      string
		TimedOut, OOMKilled bool
	}
	if err := b.call(ctx, "POST", "/"+id+"/commands", body, &result); err != nil {
		return nil, err
	}
	if result.ExitCode == nil || *result.ExitCode != 0 {
		kind := "exit"
		if result.TimedOut {
			kind = "timeout"
		} else if result.OOMKilled {
			kind = "out_of_memory"
		} else if result.ExitCode == nil {
			kind = "missing_exit"
		}
		return nil, &Failure{cause: link.ErrUnavailable, Kind: kind, Exit: result.ExitCode, Excerpt: Excerpt(result.Stderr)}
	}
	return []byte(result.Stdout), nil
}
