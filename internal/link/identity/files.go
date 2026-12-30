//go:build darwin || linux

package identity

import (
	"context"
	"fmt"

	machines "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/internal/record"
)

// Open uses a private identity directory under stateDir. Use a different
// state directory for each installation. Reopening preserves both trust lists.
func Open(stateDir string) (*Identity, error) {
	return OpenContext(context.Background(), stateDir)
}

// OpenContext is Open with cancellation for initialization and lock waits.
func OpenContext(ctx context.Context, stateDir string) (*Identity, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if stateDir == "" {
		return nil, fmt.Errorf("%w: state directory required", machines.ErrInvalid)
	}
	store, err := record.Open(stateDir, "identity")
	if err != nil {
		return nil, err
	}
	return OpenWithStore(ctx, store)
}
