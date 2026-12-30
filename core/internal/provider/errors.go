package provider

import (
	"errors"
	"fmt"
)

// Classify errors with errors.Is. A single failure can match both its
// original cause (including a callback error) and ErrSessionLost.
var (
	ErrSessionExists  = errors.New("session already exists")
	ErrUnsupported    = errors.New("unsupported session operation or setting")
	ErrInvalidRequest = errors.New("invalid provider request")
	// ErrInvalidInput means the submitted text, layout or images failed
	// preflight. It never indicates a bad setting, tool result or native error.
	ErrInvalidInput       = fmt.Errorf("%w: invalid user input", ErrInvalidRequest)
	ErrCannotAdopt        = errors.New("native completion cannot be verified")
	ErrRecoveryChanged    = errors.New("recovery evidence changed since inspection")
	ErrNoRecoveryRequired = errors.New("session does not require recovery")
	ErrSessionNotFound    = errors.New("session has no active work or checkpoint")
	ErrCapacityExceeded   = errors.New("provider concurrency limit reached")
	ErrSessionBusy        = errors.New("session already has an active run")
	ErrSessionLost        = errors.New("session requires reconciliation and explicit recovery")
	ErrConfigChanged      = errors.New("session configuration changed")
	ErrProfileBusy        = errors.New("profile already in use")
	ErrLogin              = errors.New("expected the original subscription login")
	ErrClosed             = errors.New("provider closed")
	// ErrWorkerLost alone does not invalidate other sessions. Only return
	// ErrRuntimeLost when the shared runtime can no longer serve any
	// session. It also matches ErrWorkerLost. Either may accompany
	// ErrSessionLost, which requires reconciliation before continuing.
	ErrWorkerLost  = errors.New("native worker stopped unexpectedly")
	ErrRuntimeLost = fmt.Errorf("shared runtime lost: %w", ErrWorkerLost)
	ErrIsolation   = errors.New("unexpected native tool or execution profile")
	ErrProtocol    = errors.New("invalid native response")
	ErrModel       = errors.New("model unavailable")
)

var (
	// ErrLoginRefused means that the provider did not take the login, but not why. It can
	// be revoked, or the login server is down and could not renew it.
	ErrLoginRefused = errors.New("login refused, maybe only for now")
	// ErrLoginServer means that the login could not be checked or renewed. It says
	// nothing about the login itself.
	ErrLoginServer = errors.New("login server unavailable")
)

// RefusedError means that the provider does not accept an account, although its login
// is valid. A new login does not change that. It also matches ErrLogin.
type RefusedError struct{ Refusal Refusal }

// Refusal is why a provider does not accept an account.
type Refusal string

const (
	OnHold     Refusal = "on_hold"
	Unverified Refusal = "unverified"  // The person has to verify something first.
	NotAllowed Refusal = "not_allowed" // Its organization does not allow this use.
)

func (e *RefusedError) Error() string {
	return "the provider refused the account: " + string(e.Refusal)
}
func (e *RefusedError) Unwrap() error { return ErrLogin }
