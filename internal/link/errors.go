package link

import (
	"errors"
	"fmt"
)

// Implementations wrap these errors so callers can use errors.Is.
var (
	ErrOffline     = errors.New("machine offline")
	ErrNotFound    = errors.New("machine resource not found")
	ErrConflict    = errors.New("machine resource conflict")
	ErrUnavailable = errors.New("machine capability unavailable")
	ErrDenied      = errors.New("machine access denied")
	ErrDetached    = errors.New("terminal attachment ended")
	ErrInvalid     = errors.New("invalid machine data")
)

// Validation errors identify the field without echoing commands, stdin or secrets.
func invalid(field, reason string) error {
	return fmt.Errorf("%w: %s %s", ErrInvalid, field, reason)
}
