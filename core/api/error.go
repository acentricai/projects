package api

// Error is the body of every response that is not a success.
type Error struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"` // For people. Decide by the code.

	// Only with "conflict", when an edit named an old revision: the object as it is
	// now, in the form that the route answers with after a success.
	Current any `json:"current,omitempty"`
}

type ErrorCode string

const (
	CodeInvalid     ErrorCode = "invalid"
	CodeDenied      ErrorCode = "denied"
	CodeNotFound    ErrorCode = "not_found"
	CodeConflict    ErrorCode = "conflict" // Something changed meanwhile, or the request key was used before.
	CodeTooLarge    ErrorCode = "too_large"
	CodeBusy        ErrorCode = "busy"        // Try again shortly.
	CodeOffline     ErrorCode = "offline"     // The Machine is not connected.
	CodeUnavailable ErrorCode = "unavailable" // Something Core depends on does not work now.
	CodeTimeout     ErrorCode = "timeout"     // It may still have had an effect.
	CodeInternal    ErrorCode = "internal"
)
