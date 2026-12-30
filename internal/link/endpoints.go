package link

import (
	"context"
	"net"
	"strings"
)

// EndpointHost is an optional extension for connections that start on the
// machine, the reverse of Ports.DialLoopback.
type EndpointHost interface {
	// Listen creates a private Unix socket on the machine. Each connection a
	// local process makes to it arrives at the returned listener as an
	// unmodified byte stream. Addr reports the socket path on the machine.
	// Pass it to commands through Env.
	//
	// Names are shared by every caller on the machine. Listening again under
	// the same name replaces the earlier listener. Closing the listener, or
	// losing the session that created it, removes the socket, so a process
	// fails to connect instead of waiting. Nothing is queued or replayed.
	Listen(ctx context.Context, name string) (net.Listener, error)
}

// ValidateEndpoint keeps the socket path short and free of separators.
func ValidateEndpoint(name string) error {
	const letters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	if len(name) == 0 || len(name) > 48 || !strings.Contains(letters, name[:1]) {
		return invalid("endpoint", "expected 1 to 48 letters, digits, hyphens or underscores, starting with a letter or digit")
	}
	for _, c := range name {
		if !strings.ContainsRune(letters+"_-", c) {
			return invalid("endpoint", "expected 1 to 48 letters, digits, hyphens or underscores, starting with a letter or digit")
		}
	}
	return nil
}
