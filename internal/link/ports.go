package link

import (
	"context"
	"net"
	"net/netip"
)

// Ports exposes TCP services on the machine's loopback interface. The caller
// owns any local listener, HTTP client or preview built on top of DialLoopback.
type Ports interface {
	// ListPorts discovers listeners. Discovery does not grant access to them.
	ListPorts(ctx context.Context) ([]Port, error)
	// DialLoopback opens one TCP connection to an allowed local service.
	// The context controls dialing. Close the connection to end the stream.
	DialLoopback(ctx context.Context, port uint16) (net.Conn, error)
}

// Port describes a listener. Address is informational. The dial target is
// always chosen on the remote machine's loopback interface.
type Port struct {
	Number  uint16
	Address netip.Addr // Zero value if unknown.
	Process string     // Empty if unknown.
	PID     int        // Zero if unknown.
	// Command or Terminal names what started the listening process, when
	// this machine started it and can still tell. At most one is set. A
	// program that detaches from its command or terminal may lose it.
	Command  CommandID
	Terminal TerminalID
}

// ValidatePort checks the destination number before the daemon applies policy.
func ValidatePort(port uint16) error {
	if port == 0 {
		return invalid("port", "must be between 1 and 65535")
	}
	return nil
}
