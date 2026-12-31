package remote

import (
	"context"
	"errors"
	"io"
	"sync"

	m "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/netstream"
	"github.com/acentricai/projects/internal/link/transport"
)

// Host exposes the machine and its local identity to Serve. The private
// identity and policy methods are never dispatched over the wire.
type Host interface {
	m.Machine
	Identity() *identity.Identity
}

type server struct {
	host        Host
	mu          sync.Mutex
	attachments map[string]m.Terminal
	endpoints   map[string]*hostEndpoint
}

// Serve owns one authenticated server session. Only the installation and
// machine ID bound to its handshake may serve it. A disconnected client
// releases streams and attachments, leaving the daemon itself running.
func Serve(ctx context.Context, session *transport.Session, host Host) error {
	if session == nil || !session.IsServer() || session.MachineID() == "" {
		return invalid("a server session is required")
	}
	defer session.Close()
	if host == nil || host.Identity() == nil || host.Info().ID != session.MachineID() || host.Identity().Peer().ID != session.LocalPeerID() {
		return m.ErrDenied
	}
	if !host.Info().Online {
		return m.ErrOffline
	}
	s := &server{host: host, attachments: make(map[string]m.Terminal), endpoints: make(map[string]*hostEndpoint)}
	// Operations are canceled only once the session is closed. One that
	// was canceled first could still answer `canceled`, and the client would
	// take a disconnect for the end of its own request.
	streams, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	stop := context.AfterFunc(ctx, func() { session.Close() })
	defer stop()
	var active sync.WaitGroup
	for {
		st, err := session.AcceptStream(ctx)
		if err != nil {
			session.Close()
			cancel()
			active.Wait()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, m.ErrOffline) {
				return nil
			}
			return err
		}
		active.Go(func() { s.serveStream(streams, st) })
	}
}

func (s *server) serveStream(parent context.Context, st transport.Stream) {
	defer st.Close()
	var reader frameReader
	kind, data, err := reader.read(st)
	if err != nil || kind != valueFrame {
		sendError(st, invalid("invalid request frame"))
		return
	}
	var q request
	if err := decodeRequest(data, &q); err != nil {
		sendError(st, err)
		return
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	// The client leaves its write side open while waiting. A reset or
	// disconnect cancels the operation, including a blocked log follower.
	// Uploads, terminals and forwarded streams consume that direction themselves.
	switch q.Op {
	case "write", "dial", "accept", "openTerminal", "attachTerminal":
	default:
		go func() { var b [1]byte; st.Read(b[:]); cancel() }()
	}
	if err := s.dispatch(ctx, st, q); err != nil {
		sendError(st, err)
	}
}

func respond(w io.Writer, result any, err error) error {
	if err != nil {
		return err
	}
	return writeValue(w, result)
}

func respondList[T any](ctx context.Context, w io.Writer, items []T, err error) error {
	if err != nil {
		return err
	}
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := writeValue(w, item); err != nil {
			return err
		}
	}
	return writeFrame(w, endFrame, nil)
}

func (s *server) dispatch(ctx context.Context, st transport.Stream, q request) error {
	d := s.host
	if !d.Info().Online {
		return m.ErrOffline
	}
	switch q.Op {
	case "probe":
		if p, ok := d.(interface{ CheckProcess(context.Context) bool }); ok && !p.CheckProcess(ctx) {
			return m.ErrUnavailable
		}
		return writeValue(st, d.Info())
	case "info":
		return writeValue(st, d.Info())
	case "bash":
		v, err := d.Bash(ctx, q.Program, q.Run)
		return respond(st, v, err)
	case "exec":
		v, err := d.Exec(ctx, q.Program, q.Args, q.Run)
		return respond(st, v, err)
	case "wait":
		v, err := d.WaitCommand(ctx, q.ID, q.Wait)
		return respond(st, v, err)
	case "stop":
		return respond(st, struct{}{}, d.StopCommand(ctx, q.ID))
	case "forget":
		return respond(st, struct{}{}, d.ForgetCommand(ctx, q.ID))
	case "output":
		r, err := d.OpenOutput(ctx, q.ID, q.Output)
		return sendReader(ctx, st, r, err)
	case "read":
		r, err := d.OpenFile(ctx, q.Path, q.Offset)
		return sendReader(ctx, st, r, err)
	case "write":
		return receiveFile(ctx, d, st, q)
	case "stat":
		v, err := d.Stat(ctx, q.Path)
		return respond(st, v, err)
	case "dir":
		v, err := d.ReadDir(ctx, q.Path)
		return respondList(ctx, st, v, err)
	case "mkdir":
		return respond(st, struct{}{}, d.Mkdir(ctx, q.Path))
	case "rename":
		return respond(st, struct{}{}, d.Rename(ctx, q.Path, q.To))
	case "remove":
		return respond(st, struct{}{}, d.Remove(ctx, q.Path))
	case "terminals":
		v, err := d.ListTerminals(ctx)
		return respondList(ctx, st, v, err)
	case "openTerminal", "attachTerminal":
		return s.attach(ctx, st, q)
	case "input", "resize", "detach":
		return s.control(ctx, st, q)
	case "closeTerminal":
		return respond(st, struct{}{}, d.CloseTerminal(ctx, q.Terminal))
	case "ports":
		v, err := d.ListPorts(ctx)
		return respondList(ctx, st, v, err)
	case "listen":
		return s.listen(ctx, st, q.Name)
	case "accept":
		return s.accept(ctx, st, q.Handle)
	case "dial":
		conn, err := d.DialLoopback(ctx, q.Port)
		if err != nil {
			return err
		}
		defer conn.Close()
		if err := writeValue(st, struct{}{}); err != nil {
			return err
		}
		netstream.Bridge(ctx, st, conn)
		return nil
	default:
		return invalid("unknown operation")
	}
}
