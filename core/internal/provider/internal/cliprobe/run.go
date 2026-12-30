// Package cliprobe runs short-lived CLI queries with bounded output.
package cliprobe

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

// Capture only bounded output. An unexpected diagnostic can contain account
// information, so callers classify it locally and never return the text.
type buffer struct {
	data      bytes.Buffer
	max       int
	truncated bool
}

func (b *buffer) Write(p []byte) (int, error) {
	n := len(p)
	if n > b.max-b.data.Len() {
		p = p[:b.max-b.data.Len()]
		b.truncated = true
	}
	_, err := b.data.Write(p)
	return n, err
}

// Run captures stdout and diagnostics separately. It discards partial output on failure.
func Run(ctx context.Context, cmd *exec.Cmd) ([]byte, string, error) {
	out, diagnostics := buffer{max: 256 << 10}, buffer{max: 16 << 10}
	cmd.Stdout, cmd.Stderr = &out, &diagnostics
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	if err != nil {
		return nil, diagnostics.data.String(), err
	}
	if out.truncated {
		return nil, "", fmt.Errorf("%w: CLI output too large", provider.ErrProtocol)
	}
	return out.data.Bytes(), "", nil
}
