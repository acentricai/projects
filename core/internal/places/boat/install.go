package boat

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/internal/link"
)

type deployer interface {
	Deploy(context.Context, hosts.Run, hosts.Spec, func(context.Context, hosts.Registration) error) error
}

func (b *Client) Install(ctx context.Context, r places.Ref, p places.Program) error {
	if b.Deploy == nil {
		return problem.Unavailable
	}
	if p.Accept == nil {
		return problem.Invalid
	}
	endpoint, err := b.Address(ctx, r)
	if err != nil {
		return err
	}
	spec := hosts.Spec{
		Target: "boat:" + r.ID, Root: "/opt/projects-host", Name: "default", Scope: "system",
		Mode: "websocket", Address: "0.0.0.0:7431", Endpoint: endpoint, Version: p.Version,
	}
	run := func(ctx context.Context, script string, stdin []byte) ([]byte, error) {
		return b.installCommand(ctx, r.ID, r.Key, script, stdin)
	}
	var refused error
	err = b.Deploy.Deploy(ctx, run, spec, func(ctx context.Context, reg hosts.Registration) error {
		refused = p.Accept(ctx, places.Host{Key: reg.PublicKey, Address: reg.Endpoint})
		return refused
	})
	if refused != nil {
		// Deploy returns the refusal, possibly wrapped with a rollback failure.
		return err
	}
	return placeError(err)
}

// Only these fields are suitable for diagnostics: Boat responses can contain
// private routes and arbitrary sandbox output, including the Host registration.
type failure struct {
	stage         string
	cause         error
	Kind, Excerpt string
	HTTP          int
	Exit          *int
}

func (f *failure) Error() string { return f.cause.Error() }
func (f *failure) Unwrap() error { return f.cause }

func (f *failure) LogValue() slog.Value {
	attrs := []slog.Attr{slog.String("kind", f.Kind)}
	if f.stage != "" {
		attrs = append(attrs, slog.String("stage", f.stage))
	}
	if f.HTTP != 0 {
		attrs = append(attrs, slog.Int("status", f.HTTP))
	}
	if f.Exit != nil {
		attrs = append(attrs, slog.Int("exit", *f.Exit))
	}
	if f.Excerpt != "" {
		attrs = append(attrs, slog.String("excerpt", f.Excerpt))
	}
	return slog.GroupValue(attrs...)
}

// Only the kind and fixed diagnostics cross the place boundary. In particular
// the deployer's underlying error can contain private paths and endpoints.
func placeError(err error) error {
	if err == nil {
		return nil
	}
	kind, ok := problem.Of(err)
	if !ok {
		switch {
		case errors.Is(err, link.ErrDenied):
			kind = problem.Denied
		case errors.Is(err, link.ErrConflict):
			kind = problem.Conflict
		case errors.Is(err, link.ErrInvalid):
			kind = problem.Invalid
		case errors.Is(err, link.ErrNotFound):
			kind = problem.NotFound
		case errors.Is(err, context.Canceled):
			return context.Canceled
		case errors.Is(err, context.DeadlineExceeded):
			return context.DeadlineExceeded
		default:
			kind = problem.Unavailable
		}
	}
	var api *failure
	var install *hosts.Failure
	f := failure{Kind: kind.Error()}
	if errors.As(err, &api) {
		f = *api
	}
	if errors.As(err, &install) {
		f.stage = install.Error()
	} else if api == nil {
		return kind
	}
	f.cause = kind
	return &f
}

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
		return nil, &failure{cause: link.ErrUnavailable, Kind: kind, Exit: result.ExitCode, Excerpt: Excerpt(result.Stderr)}
	}
	return []byte(result.Stdout), nil
}
