package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/acentricai/projects/host/internal/host"
	"github.com/acentricai/projects/internal/link/protocol"
)

// A subscription is a sequence of bounded, independently authorized reads.
// A transport interruption after the initial snapshot can resume at the
// last page we actually printed. Core errors, including revocation, are final.
func watchEvents(ctx context.Context, input protocol.Request, stdout, stderr io.Writer) int {
	base := slices.Clip(input.Args)
	var once, resumable bool
	for _, arg := range base[2:] {
		switch {
		case arg == "--after" || arg == "-after" || strings.HasPrefix(arg, "--after=") || strings.HasPrefix(arg, "-after="):
			resumable = true
		case arg == "--":
			fmt.Fprintln(stderr, "tools: unexpected -- in watch flags")
			return 2
		case arg == "--once" || arg == "-once":
			once = true
		case strings.HasPrefix(arg, "--once=") || strings.HasPrefix(arg, "-once="):
			_, v, _ := strings.Cut(arg, "=")
			once, _ = strconv.ParseBool(v)
		}
	}
	var retryUntil time.Time
	for {
		result, err := host.Invoke(ctx, host.ToolsSocket(), input)
		if err != nil {
			if resumable && ctx.Err() == nil {
				if retryUntil.IsZero() {
					retryUntil = time.Now().Add(30 * time.Second)
				}
				if time.Now().Before(retryUntil) {
					select {
					case <-ctx.Done():
						return 1
					case <-time.After(500 * time.Millisecond):
						continue
					}
				}
			}
			fmt.Fprintln(stderr, "tools:", err)
			return 1
		}
		if result.ExitCode != 0 {
			stderr.Write(result.Stderr)
			return result.ExitCode
		}
		var page struct {
			Cursor *int64            `json:"cursor"`
			Events []json.RawMessage `json:"events"`
		}
		if json.Unmarshal(result.Stdout, &page) != nil || page.Cursor == nil || page.Events == nil {
			fmt.Fprintln(stderr, "tools: invalid event page")
			return 1
		}
		for _, e := range page.Events {
			if err := json.NewEncoder(stdout).Encode(e); err != nil {
				return 1
			}
			if once {
				return 0
			}
		}
		resumable = true
		retryUntil = time.Time{}
		input.Args = append(base, "--after="+strconv.FormatInt(*page.Cursor, 10))
	}
}
