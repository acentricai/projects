package transport

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	yamux "github.com/libp2p/go-yamux/v5"

	machines "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
)

type settings struct {
	protocol       string
	expectedClient identity.PeerID
	mux            *yamux.Config
	recheck        time.Duration
	early          bool
}

func defaults() settings {
	cfg := yamux.DefaultConfig()
	cfg.LogOutput = io.Discard
	cfg.MaxIncomingStreams = 256
	cfg.AcceptBacklog = 256
	cfg.MaxStreamWindowSize = 512 << 10
	cfg.MaxMessageSize = 32 << 10
	cfg.KeepAliveInterval = 30 * time.Second
	cfg.ConnectionWriteTimeout = 10 * time.Second
	return settings{protocol: Protocol, mux: cfg, recheck: 30 * time.Second}
}

// Session owns a single authenticated connection. Either peer can open
// streams. All methods may be called concurrently.
type Session struct {
	end      *endpoint
	mux      *yamux.Session
	incoming chan *yamux.Stream
	protocol string
	denied   *atomic.Bool
}

// Closing a session aborts its streams. Avoid a blocking TLS close_notify
// exchange when both ends close at once or the underlying path is stalled.
type sessionConn struct{ *tls.Conn }

func (c sessionConn) Close() error { return c.NetConn().Close() }

// earlyConn takes the machine's decision off the stream before Yamux reads
// from it. Only one goroutine reads.
type earlyConn struct {
	sessionConn
	admitted bool
	denied   *atomic.Bool
}

func (c *earlyConn) Read(p []byte) (int, error) {
	if !c.admitted {
		if err := readDecision(c.sessionConn); err != nil {
			c.denied.Store(errors.Is(err, machines.ErrDenied))
			return 0, err
		}
		c.admitted = true
	}
	return c.sessionConn.Read(p)
}

func startSession(conn *tls.Conn, e *endpoint, cfg settings) (*Session, error) {
	start := yamux.Client
	if e.server {
		start = yamux.Server
	}
	denied := new(atomic.Bool)
	var raw net.Conn = sessionConn{conn}
	if cfg.early {
		raw = &earlyConn{sessionConn: sessionConn{conn}, denied: denied}
	}
	mux, err := start(raw, cfg.mux, nil)
	if err != nil {
		return nil, err
	}
	s := &Session{
		end: e, mux: mux, incoming: make(chan *yamux.Stream),
		protocol: conn.ConnectionState().NegotiatedProtocol, denied: denied,
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		defer cancel()
		s.receive()
	}()
	go s.watchTrust(ctx, cfg.recheck)
	return s, nil
}

func (s *Session) receive() {
	// Use one accept loop per session so canceled AcceptStream calls never
	// leave a goroutine behind to consume the next stream.
	for {
		stream, err := s.mux.AcceptStream()
		if err != nil {
			return
		}
		select {
		case s.incoming <- stream:
		case <-s.Done():
			return
		}
	}
}

func (s *Session) watchTrust(lifetime context.Context, interval time.Duration) {
	// Check the host grant immediately to schedule its exact expiry even
	// when no new streams are opened. Re-read it on renewal or revocation.
	host := s.end.server
	delay := interval
	if host {
		delay = 0
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-s.Done():
			return
		case <-timer.C:
			delay = interval
			ctx, cancel := context.WithTimeout(lifetime, interval)
			var err error
			if host {
				var grant identity.TrustedPeer
				grant, err = s.end.local.ClientGrant(ctx, s.end.peer.PublicKey)
				delay = min(delay, 5*time.Second)
				if !grant.ExpiresAt.IsZero() {
					delay = min(delay, time.Until(grant.ExpiresAt))
				}
			} else {
				err = s.end.authorize(ctx)
			}
			cancel()
			if err != nil {
				s.Close()
				return
			}
			timer.Reset(delay)
		}
	}
}

// Recheck reloads trust immediately. Lost authorization or a storage failure
// closes the session and all active streams. Cancellation of ctx is local.
func (s *Session) Recheck(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.mux.IsClosed() {
		return machines.ErrOffline
	}
	if err := s.end.authorize(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.Close()
		return err
	}
	return nil
}

// Peer returns the authenticated remote identity.
func (s *Session) Peer() identity.Peer {
	p := s.end.peer
	p.PublicKey = bytes.Clone(p.PublicKey)
	return p
}

// MachineID identifies the machine bound to this session.
func (s *Session) MachineID() machines.MachineID { return s.end.machine }

// IsServer reports whether this endpoint authenticated the peer as a client.
func (s *Session) IsServer() bool { return s.end.server }

// LocalPeerID identifies the installation whose trust policy governs the session.
func (s *Session) LocalPeerID() identity.PeerID { return s.end.local.Peer().ID }

// Protocol reports the negotiated wire version.
func (s *Session) Protocol() string { return s.protocol }

// Denied reports whether the machine refused an EarlyClient. A session that
// ends without a decision was lost instead.
func (s *Session) Denied() bool { return s.denied.Load() }

// Done closes when the session shuts down, including after connection loss.
func (s *Session) Done() <-chan struct{} { return s.mux.CloseChan() }

// Close ends this session and unblocks pending stream operations.
func (s *Session) Close() error { return s.mux.Close() }

// Stream carries bytes in both directions. CloseWrite sends EOF while
// preserving the read half. Reset interrupts both directions immediately.
type Stream interface {
	net.Conn
	CloseWrite() error
	Reset() error
}

// OpenStream starts an independent stream. ctx bounds opening only.
// To cancel an established stream use Reset.
func (s *Session) OpenStream(ctx context.Context) (Stream, error) {
	if err := s.Recheck(ctx); err != nil {
		return nil, err
	}
	st, err := s.mux.OpenStream(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if s.mux.IsClosed() {
			return nil, machines.ErrOffline
		}
		return nil, err
	}
	return &stream{Stream: st}, nil
}

// AcceptStream waits for a peer-initiated stream. ctx bounds the wait only.
func (s *Session) AcceptStream(ctx context.Context) (Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.Done():
		return nil, machines.ErrOffline
	case st := <-s.incoming:
		if err := s.Recheck(ctx); err != nil {
			st.Reset()
			return nil, err
		}
		return &stream{Stream: st}, nil
	}
}

// Serialize same-direction calls while allowing one read and one write to
// proceed concurrently. Close, Reset and deadlines must always interrupt I/O.
type stream struct {
	Stream
	readMu, writeMu sync.Mutex
}

func (s *stream) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	s.readMu.Lock()
	defer s.readMu.Unlock()
	return s.Stream.Read(b)
}

func (s *stream) Write(b []byte) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.Stream.Write(b)
}
