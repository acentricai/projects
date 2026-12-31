// Package transport authenticates an existing connection and multiplexes
// independent streams over it. The application chooses how to connect.
package transport

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"time"

	machines "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/internal/peertls"
)

// Protocol is the ALPN identifier for this wire format.
const Protocol = "projects-host"

const handshakeTimeout = 10 * time.Second

// refusalTimeout bounds how long a machine waits for a refused client to leave.
const refusalTimeout = time.Second

// Client authenticates the expected machine. It takes ownership of conn,
// including on failure. ctx controls setup only.
func Client(ctx context.Context, conn net.Conn, local *identity.Identity, target machines.MachineID) (*Session, error) {
	return establish(ctx, conn, local, target, false, defaults())
}

// EarlyClient is Client without the wait for the machine's decision, which
// saves a round trip. It returns once the machine has proved who it is, so
// streams can be opened and requests sent right away. The machine reads them
// only after it has admitted this client. If it refuses, the session ends and
// Denied reports true. Nothing the machine sends is used before it decides.
func EarlyClient(ctx context.Context, conn net.Conn, local *identity.Identity, target machines.MachineID) (*Session, error) {
	cfg := defaults()
	cfg.early = true
	return establish(ctx, conn, local, target, false, cfg)
}

// Server authenticates an authorized client for this machine. The machine
// always uses Server, even when it initiated the underlying connection.
// It takes ownership of conn, including on failure. ctx controls setup only.
func Server(ctx context.Context, conn net.Conn, local *identity.Identity, machine machines.MachineID) (*Session, error) {
	return establish(ctx, conn, local, machine, true, defaults())
}

type endpoint struct {
	local   *identity.Identity
	machine machines.MachineID
	server  bool
	peer    identity.Peer

	protocol byte // Of the Host, if this is a client.
}

func (e *endpoint) authorize(ctx context.Context) error {
	if e.server {
		return e.local.AuthorizeClient(ctx, e.peer.PublicKey)
	}
	return e.local.VerifyMachine(ctx, e.machine, e.peer.PublicKey)
}

func establish(ctx context.Context, raw net.Conn, local *identity.Identity, machine machines.MachineID, server bool, cfg settings) (session *Session, err error) {
	if raw == nil {
		return nil, fmt.Errorf("%w: missing connection", machines.ErrInvalid)
	}
	defer func() {
		if session == nil {
			raw.Close()
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if server || cfg.protocol != ReverseProtocol {
		if err := machine.Validate(); err != nil {
			return nil, err
		}
	}
	if server && cfg.protocol == ReverseProtocol {
		if err := cfg.expectedClient.Validate(); err != nil {
			return nil, err
		}
	}
	if err := local.Peer().Validate(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	// Cover the encrypted admission exchange as well as the TLS handshake.
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	e := &endpoint{local: local, machine: machine, server: server}
	conn, err := e.handshake(ctx, raw, cfg)
	stop()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	return startSession(conn, e, cfg)
}

func (e *endpoint) handshake(ctx context.Context, raw net.Conn, cfg settings) (*tls.Conn, error) {
	protocol := cfg.protocol
	var pins []machines.MachineID
	conn, err := peertls.Handshake(ctx, raw, e.local, protocol, e.server, func(peer identity.Peer) error {
		var err error
		e.peer = peer
		if !e.server {
			// Check the expected machine before offering a client identity.
			if protocol == ReverseProtocol {
				pins, err = e.reversePins(ctx)
				return err
			}
			return e.authorize(ctx)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if e.server {
		if _, err := conn.Write([]byte{HostProtocol}); err != nil {
			return nil, err
		}
	} else {
		var v [1]byte
		if _, err := io.ReadFull(conn, v[:]); err != nil {
			return nil, err
		}
		e.protocol = v[0]
		if v[0] < oldestHostProtocol {
			return nil, &UnsupportedProtocol{Host: e.peer.MachineID(), Version: v[0]}
		}
	}
	if protocol == ReverseProtocol {
		err = e.admitReverse(ctx, conn, cfg.expectedClient, pins)
	} else {
		err = e.admit(ctx, conn, cfg.early)
	}
	if err != nil {
		return nil, fmt.Errorf("transport admission: %w", err)
	}
	return conn, nil
}

// TLS 1.3 clients can finish before the server accepts their certificate.
// Require an explicit server decision before the server starts Yamux and before
// the client reads from it. An early client leaves its half to the session.
// Direct sessions also bind a fixed-size digest of the logical machine ID.
func (e *endpoint) admit(ctx context.Context, conn *tls.Conn, early bool) error {
	target := sha256.Sum256([]byte(e.machine))
	if e.server {
		var requested [sha256.Size]byte
		if _, err := io.ReadFull(conn, requested[:]); err != nil {
			return err
		}
		if requested != target {
			refuse(conn)
			return machines.ErrDenied
		}
	} else if _, err := conn.Write(target[:]); err != nil {
		return err
	}
	if e.server {
		if err := e.authorize(ctx); err != nil {
			refuse(conn)
			return err
		}
		_, err := conn.Write([]byte{1})
		return err
	}
	if early {
		return nil
	}
	return readDecision(conn)
}

func readDecision(conn io.Reader) error {
	var status [1]byte
	if _, err := io.ReadFull(conn, status[:]); err != nil {
		return err
	}
	if status[0] != 1 {
		return machines.ErrDenied
	}
	return nil
}

// refuse tells a client no and waits for it to leave. Closing with an early
// request still unread would reset the connection, which can discard the answer
// before the client sees it.
func refuse(conn *tls.Conn) {
	if _, err := conn.Write([]byte{0}); err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(refusalTimeout))
	_, _ = io.Copy(io.Discard, conn)
}

// HostProtocol is what a Host built from this source speaks. The Host sends it
// inside TLS, before either admission exchange. Keep the ALPN and this byte as they
// are, so that Core can always tell how old a Host is.
//
// Hosts are older than Core until they are updated, and newer after Core has gone back
// to its previous release. So neither side may need the other to be of its own version:
//
//   - A Host refuses a request with a field or an operation it does not know. Core
//     ignores what it does not know in a reply. Adding a field to either is fine.
//   - Raise the number together with a request that Core must not send to an older Host,
//     and let Core look at the number first.
//   - A Host goes on serving the requests of the previous release of Core.
//
// Version 2 takes the input and size of a terminal on the stream of its attachment.
const HostProtocol byte = 2

// oldestHostProtocol goes up only when Core stops supporting older Hosts. Personal
// Machines with one are offline then until their owner installs the Host again.
const oldestHostProtocol byte = 1

// UnsupportedProtocol means that the Host is too old. It may only be attributed to the
// authenticated Host key.
type UnsupportedProtocol struct {
	Host    machines.MachineID
	Version byte
}

func (e *UnsupportedProtocol) Error() string {
	return fmt.Sprintf("unsupported Host protocol %d (need %d)", e.Version, oldestHostProtocol)
}
