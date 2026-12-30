package transport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"net"

	m "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
)

// ReverseProtocol selects machine-initiated admission. TLS roles, stream
// multiplexing and the Machine protocol are the same as on direct sessions.
const ReverseProtocol = "projects-reverse"

// ReverseClient authenticates an incoming machine against the local pins.
// It takes ownership of conn, including on failure. The negotiated machine
// ID is available from Session.MachineID after successful admission.
func ReverseClient(ctx context.Context, conn net.Conn, local *identity.Identity) (*Session, error) {
	cfg := defaults()
	cfg.protocol = ReverseProtocol
	return establish(ctx, conn, local, "", false, cfg)
}

// ReverseServer authenticates the particular client the machine dialed.
// It takes ownership of conn, including on failure. The client must also
// hold a current grant for this installation.
func ReverseServer(ctx context.Context, conn net.Conn, local *identity.Identity, machine m.MachineID, expected identity.PeerID) (*Session, error) {
	cfg := defaults()
	cfg.protocol = ReverseProtocol
	cfg.expectedClient = expected
	return establish(ctx, conn, local, machine, true, cfg)
}

// A single installation key can be pinned for multiple logical machines.
// Require a matching pin before offering a client certificate. Resolve the
// exact ID inside the encrypted connection after both peers prove possession.
func (e *endpoint) reversePins(ctx context.Context) ([]m.MachineID, error) {
	trusted, err := e.local.TrustedMachines(ctx)
	if err != nil {
		return nil, err
	}
	var pins []m.MachineID
	for _, pin := range trusted {
		if bytes.Equal(pin.Peer.PublicKey, e.peer.PublicKey) {
			pins = append(pins, pin.ID)
		}
	}
	if len(pins) == 0 {
		return nil, m.ErrDenied
	}
	return pins, nil
}

func (e *endpoint) admitReverse(ctx context.Context, conn net.Conn, expected identity.PeerID, pins []m.MachineID) error {
	// Only send the machine selector to the intended authorized client.
	// The client must acknowledge the exact machine before Yamux starts.
	var status [1]byte
	if e.server {
		err := e.authorize(ctx)
		if expected != e.peer.ID {
			err = m.ErrDenied
		}
		if err != nil {
			_, _ = conn.Write([]byte{0})
			return err
		}
		target := sha256.Sum256([]byte(e.machine))
		if _, err := conn.Write(append([]byte{1}, target[:]...)); err != nil {
			return err
		}
		if _, err := io.ReadFull(conn, status[:]); err != nil {
			return err
		}
		if status[0] != 1 {
			return m.ErrDenied
		}
		return nil
	}
	if _, err := io.ReadFull(conn, status[:]); err != nil {
		return err
	}
	if status[0] != 1 {
		return m.ErrDenied
	}
	var target [sha256.Size]byte
	if _, err := io.ReadFull(conn, target[:]); err != nil {
		return err
	}
	for _, id := range pins {
		if sha256.Sum256([]byte(id)) == target {
			e.machine = id
			break
		}
	}
	if e.machine == "" {
		_, _ = conn.Write([]byte{0})
		return m.ErrDenied
	}
	if err := e.authorize(ctx); err != nil {
		_, _ = conn.Write([]byte{0})
		return err
	}
	_, err := conn.Write([]byte{1})
	return err
}
