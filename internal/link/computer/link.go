package computer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/transport"
	"github.com/coder/websocket"
)

// One JSON request and reply per authenticated stream. Add fields without
// changing existing meanings. This is separate from the Host protocol.
const protocol = 1

type request struct {
	Version int    `json:"version"`
	Op      string `json:"op"`
	Start
}

type reply struct {
	Version int    `json:"version"`
	Error   string `json:"error,omitempty"`
	Host    *Host  `json:"host,omitempty"`
	Info    *Info  `json:"info,omitempty"`
}

var codes = map[string]error{"invalid": link.ErrInvalid, "denied": link.ErrDenied, "missing": link.ErrNotFound, "conflict": link.ErrConflict, "unavailable": link.ErrUnavailable}

// Serve serves one Core. Closing the session also ends idle streams.
func Serve(ctx context.Context, s *transport.Session, svc Service) error {
	defer s.Close()
	for {
		stream, err := s.AcceptStream(ctx)
		if err != nil {
			return err
		}
		go func() {
			defer stream.Close()
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			deadline, _ := ctx.Deadline()
			_ = stream.SetDeadline(deadline)
			var q request
			if err := json.NewDecoder(io.LimitReader(stream, 32<<10)).Decode(&q); err != nil {
				_ = stream.Reset()
				return
			}
			r := reply{Version: protocol}
			if err := dispatch(ctx, svc, q, &r); err != nil {
				r.Error = "unavailable"
				for code, e := range codes {
					if errors.Is(err, e) {
						r.Error = code
						break
					}
				}
			}
			_ = json.NewEncoder(stream).Encode(r)
		}()
	}
}

func dispatch(ctx context.Context, svc Service, q request, r *reply) error {
	if q.Version != protocol || q.Op != "info" && !q.Ref.Valid() {
		return link.ErrInvalid
	}
	switch q.Op {
	case "start":
		h, err := svc.Start(ctx, q.Start)
		r.Host = &h
		return err
	case "state":
		h, err := svc.State(ctx, q.Ref)
		r.Host = &h
		return err
	case "stop":
		return svc.Stop(ctx, q.Ref)
	case "remove":
		return svc.Remove(ctx, q.Ref)
	case "info":
		v, err := svc.Info(ctx)
		r.Info = &v
		return err
	default:
		return link.ErrInvalid
	}
}

type Client struct{ session *transport.Session }

var _ Service = (*Client)(nil)

// Dial checks the connection's previously pinned identity. The WebSocket
// is just a byte carrier. Never follow a redirect with the handshake.
func Dial(ctx context.Context, base string, core *identity.Identity, id link.MachineID) (*Client, error) {
	ws, _, err := websocket.Dial(ctx, base+"/connection", &websocket.DialOptions{HTTPClient: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}})
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(-1)
	s, err := transport.Client(ctx, websocket.NetConn(context.Background(), ws, websocket.MessageBinary), core, id)
	if err != nil {
		return nil, err
	}
	return &Client{s}, nil
}

func (c *Client) Close() error          { return c.session.Close() }
func (c *Client) Done() <-chan struct{} { return c.session.Done() }
func (c *Client) call(ctx context.Context, op string, arg Start) (reply, error) {
	var r reply
	s, err := c.session.OpenStream(ctx)
	if err != nil {
		return r, err
	}
	defer s.Close()
	stop := context.AfterFunc(ctx, func() { _ = s.Reset() })
	defer stop()
	if err = json.NewEncoder(s).Encode(request{protocol, op, arg}); err == nil {
		err = json.NewDecoder(s).Decode(&r)
	}
	if err != nil {
		if ctx.Err() != nil {
			return r, ctx.Err()
		}
		return r, link.ErrOffline
	}
	if r.Version != protocol {
		return r, link.ErrUnavailable
	}
	if r.Error != "" {
		if e := codes[r.Error]; e != nil {
			return r, e
		}
		return r, link.ErrUnavailable
	}
	return r, nil
}

func (c *Client) host(ctx context.Context, op string, arg Start) (Host, error) {
	r, err := c.call(ctx, op, arg)
	if err != nil {
		return Host{}, err
	}
	if r.Host == nil || r.Host.Ref != arg.Ref {
		return Host{}, link.ErrInvalid
	}
	if _, err = identity.PeerFromKey(r.Host.PublicKey); err != nil {
		return Host{}, err
	}
	return *r.Host, nil
}

func (c *Client) Start(ctx context.Context, arg Start) (Host, error) {
	return c.host(ctx, "start", arg)
}

func (c *Client) State(ctx context.Context, ref Ref) (Host, error) {
	return c.host(ctx, "state", Start{Ref: ref})
}

func (c *Client) Stop(ctx context.Context, ref Ref) error {
	_, err := c.call(ctx, "stop", Start{Ref: ref})
	return err
}

func (c *Client) Remove(ctx context.Context, ref Ref) error {
	_, err := c.call(ctx, "remove", Start{Ref: ref})
	return err
}

func (c *Client) Info(ctx context.Context) (Info, error) {
	r, err := c.call(ctx, "info", Start{})
	if err != nil {
		return Info{}, err
	}
	if r.Info == nil {
		return Info{}, link.ErrInvalid
	}
	return *r.Info, nil
}
