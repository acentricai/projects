package link

import (
	"errors"
	"fmt"
)

// Implementations wrap these errors so callers can use errors.Is.
var (
	ErrOffline = errors.New("machine offline")
	// ErrNotSent is local proof that the connection failed before a request
	// could be written. An ordinary ErrOffline may follow execution.
	ErrNotSent     = fmt.Errorf("%w: request not sent", ErrOffline)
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
