package accounts

import (
	"errors"

	"github.com/acentricai/projects/core/internal/provider"
)

// Refused says whether ValidateChoice refused the choice itself. Any other error
// says nothing about it, for example that the provider cannot be reached.
func Refused(err error) bool {
	for _, target := range []error{ErrDenied, ErrInvalid, ErrEffortRequired, provider.ErrModel, provider.ErrUnsupported} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}
