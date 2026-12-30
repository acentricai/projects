// Package host contains the Machine-side implementation of tools.
package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"time"

	"github.com/acentricai/projects/internal/link/protocol"
)

var ErrOffline = errors.New("cannot reach the tools service. Check TOOLS_SOCKET and try again")

// Invoke sends one command. Never replay a request after an ambiguous
// failure. A command may already have taken effect when the session drops.
func Invoke(ctx context.Context, socket string, input protocol.Request) (protocol.Result, error) {
	var zero protocol.Result
	if socket == "" {
		return zero, ErrOffline
	}
	if !input.Valid() {
		return zero, errors.New("expected UTF-8 arguments and at most 16 MiB of stdin")
	}
	data, err := json.Marshal(input)
	if err != nil || len(data) > protocol.MaxWire {
		return zero, errors.New("command is too large")
	}
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", socket)
			},
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://local"+protocol.ToolsPath, bytes.NewReader(data))
	if err != nil {
		return zero, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		// Transport errors include the internal URL and the local socket path.
		switch {
		case errors.Is(err, context.Canceled):
			return zero, context.Canceled
		case errors.Is(err, context.DeadlineExceeded):
			return zero, errors.New("tools service timed out")
		case errors.Is(err, fs.ErrPermission):
			return zero, errors.New("permission denied connecting to the tools service")
		default:
			return zero, ErrOffline
		}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return zero, errors.New("the tools service could not complete the command")
	}
	result := protocol.Result{ExitCode: -1}
	if !protocol.DecodeResult(res.Body, &result) || !result.Valid() {
		return zero, errors.New("incomplete or invalid tools response")
	}
	return result, nil
}
