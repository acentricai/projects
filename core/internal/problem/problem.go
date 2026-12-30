package problem

import (
	"errors"
	"fmt"
)

// Kind says what a caller can do about an error. It is itself an error, so
// errors.Is(err, problem.NotFound) works.
type Kind string

func (k Kind) Error() string { return string(k) }

// The values are also the error codes of the API.
const (
	Invalid     Kind = "invalid"
	Denied      Kind = "denied"
	NotFound    Kind = "not_found"
	Conflict    Kind = "conflict" // The state, or an earlier request with this key, disagrees.
	TooLarge    Kind = "too_large"
	Busy        Kind = "busy"        // Try again shortly.
	Offline     Kind = "offline"     // The Machine is not connected.
	Unavailable Kind = "unavailable" // Something Core depends on does not work now.
)

type described struct {
	kind error
	text string
}

func (d described) Error() string { return d.text }
func (d described) Unwrap() error { return d.kind }

// Errorf returns an error of this kind with a text for the caller, such as
// problem.NotFound.Errorf("there is no member %s", id).
//
// People and agents see the whole text, also of errors that wrap it. Never put
// credentials, paths of Core or the errors of other systems in it.
func (k Kind) Errorf(format string, args ...any) error {
	return described{k, fmt.Sprintf(format, args...)}
}

// Of returns the kind of an error, or false for an unexpected one, whose text
// must not be shown.
func Of(err error) (Kind, bool) {
	var k Kind
	ok := errors.As(err, &k)
	return k, ok
}
