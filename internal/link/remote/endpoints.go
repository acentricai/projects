package remote

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	m "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/internal/forward"
	"github.com/acentricai/projects/internal/link/transport"
)

var _ m.EndpointHost = (*Client)(nil)

// Handle identifies one registration. Accepts for a replaced listener fail
// instead of taking connections meant for its successor.
type endpointInfo struct{ Path, Handle string }

// endpointListener delivers connections that processes on the machine make
// to its socket. It belongs to the session that created it. Listen again
// after a reconnect.
type endpointListener struct {
	client  *Client
	handle  string
	addr    net.UnixAddr
	control *operation
	ctx     context.Context
	cancel  context.CancelFunc
	once    sync.Once
}

// Listen exposes name as a private Unix socket on the machine. Every stream
// travels inside the existing session, so the client opens no port.
func (api *machineAPI) Listen(ctx context.Context, name string) (net.Listener, error) {
	if err := m.ValidateEndpoint(name); err != nil {
		return nil, err
	}
	c := api.resolve()
	if c == nil {
		return nil, m.ErrOffline
	}
	var info endpointInfo
	control, err := c.connect(ctx, request{Op: "listen", Name: name}, &info)
	if err != nil {
		return nil, err
	}
	life, cancel := context.WithCancel(context.Background())
	l := &endpointListener{
		client: c, handle: info.Handle, control: control, ctx: life, cancel: cancel,
		addr: net.UnixAddr{Name: info.Path, Net: "unix"},
	}
	// The host ends the control stream when the session drops or another
	// listener takes the name. Either way pending accepts must return.
	go func() {
		var b [1]byte
		control.Read(b[:])
		l.Close()
	}()
	return l, nil
}

// Accept waits for the next connection on the original session.
func (l *endpointListener) Accept() (net.Conn, error) {
	op, err := l.client.connect(l.ctx, request{Op: "accept", Handle: l.handle}, &struct{}{})
	if err != nil {
		if l.ctx.Err() != nil {
			return nil, net.ErrClosed
		}
		return nil, err
	}
	return op.Stream, nil
}

// Close removes the socket. Accepted connections stay open.
func (l *endpointListener) Close() error {
	l.once.Do(func() {
		l.cancel()
		l.control.Reset()
	})
	return nil
}

func (l *endpointListener) Addr() net.Addr { return &l.addr }

// hostEndpoint is the server side of one listener within a session.
type hostEndpoint struct {
	ln    net.Listener
	conns chan net.Conn
	stop  chan struct{}
	done  chan struct{}
}

// pump takes connections off the socket so that a waiting accept stream can
// be canceled without closing the listener.
func (e *hostEndpoint) pump() {
	defer close(e.done)
	for {
		conn, err := e.ln.Accept()
		if err != nil {
			return
		}
		if !e.offer(conn) {
			return
		}
	}
}

func (e *hostEndpoint) offer(conn net.Conn) bool {
	select {
	case e.conns <- conn:
		return true
	case <-e.stop:
		conn.Close()
		return false
	}
}

func (s *server) listen(ctx context.Context, st transport.Stream, name string) error {
	h, ok := s.host.(m.EndpointHost)
	if !ok {
		return m.ErrUnavailable
	}
	ln, err := h.Listen(ctx, name)
	if err != nil {
		return err
	}
	e := &hostEndpoint{ln: ln, conns: make(chan net.Conn), stop: make(chan struct{}), done: make(chan struct{})}
	handle := rand.Text()
	s.mu.Lock()
	s.endpoints[handle] = e
	s.mu.Unlock()
	go e.pump()
	defer func() {
		close(e.stop)
		ln.Close()
		<-e.done
		s.mu.Lock()
		delete(s.endpoints, handle)
		s.mu.Unlock()
	}()
	if err := writeValue(st, endpointInfo{Path: ln.Addr().String(), Handle: handle}); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return nil
	case <-e.done:
		return fmt.Errorf("%w: endpoint replaced or closed", m.ErrUnavailable)
	}
}

func (s *server) accept(ctx context.Context, st transport.Stream, handle string) error {
	s.mu.Lock()
	e := s.endpoints[handle]
	s.mu.Unlock()
	if e == nil {
		return fmt.Errorf("%w: endpoint", m.ErrNotFound)
	}
	// The client sends nothing while it waits, so a read ends only when it
	// resets the stream. Notice that before handing it a connection.
	gone, watched := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		var b [1]byte
		_, err := st.Read(b[:])
		var timeout net.Error
		if !errors.As(err, &timeout) || !timeout.Timeout() {
			close(gone)
		}
	}()
	var conn net.Conn
	select {
	case conn = <-e.conns:
	case <-gone:
	case <-e.stop:
	case <-e.done:
	case <-ctx.Done():
	}
	st.SetReadDeadline(time.Now())
	<-watched
	st.SetReadDeadline(time.Time{})
	if conn == nil {
		select {
		case <-gone:
			return nil
		default:
			return fmt.Errorf("%w: endpoint closed", m.ErrUnavailable)
		}
	}
	// Nothing of this connection has been consumed, so another accept can
	// still take it if this stream has gone away.
	select {
	case <-gone:
		go e.offer(conn)
		return nil
	default:
	}
	if err := writeValue(st, struct{}{}); err != nil {
		go e.offer(conn)
		return nil
	}
	defer conn.Close()
	forward.Bridge(ctx, st, conn)
	return nil
}
