package remote

import (
	"context"
	"fmt"
	"net"
	"time"

	m "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/transport"
)

// Client implements Machine for one authenticated session. It is safe for
// concurrent use. Close the client to end the session.
type Client struct {
	machineAPI
	session *transport.Session
	info    m.Info
}

// Resolve once per request. The operation and any stream it returns stay
// bound to that client even if the manager selects a different route.
type machineAPI struct {
	resolve func() *Client
}

var _ m.Machine = (*Client)(nil)

// NewClient takes ownership of a client-side session and fetches the initial
// machine details. On setup failure the session is closed.
func NewClient(ctx context.Context, session *transport.Session) (*Client, error) {
	if session == nil || session.IsServer() || session.MachineID() == "" {
		return nil, invalid("a client session is required")
	}
	c := &Client{session: session}
	c.resolve = func() *Client { return c }
	info, err := call[m.Info](ctx, &c.machineAPI, request{Op: "info"})
	if err == nil && info.ID != session.MachineID() {
		err = m.ErrDenied
	}
	if err == nil && !info.Online {
		err = m.ErrOffline
	}
	if err != nil {
		session.Close()
		if session.Denied() {
			err = m.ErrDenied
		}
		return nil, err
	}
	c.info = info
	return c, nil
}

func (c *Client) Close() error          { return c.session.Close() }
func (c *Client) Done() <-chan struct{} { return c.session.Done() }

func (c *Client) Info() m.Info {
	info := c.info
	select {
	case <-c.Done():
		info.Online = false
	default:
	}
	return info
}

// A canceled operation resets its own stream. Successful terminal and port
// setup transfer stream ownership to the returned object.
type operation struct {
	transport.Stream
	stop   func() bool
	client *Client
	ctx    context.Context
}

func (api *machineAPI) begin(ctx context.Context, q request) (*operation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c := api.resolve()
	if c == nil {
		return nil, m.ErrNotSent
	}
	st, err := c.session.OpenStream(ctx)
	if err == m.ErrOffline {
		return nil, m.ErrNotSent
	}
	if err != nil {
		return nil, err
	}
	// From the first write onward even a disconnect is ambiguous.
	op := &operation{Stream: st, ctx: ctx, client: c, stop: context.AfterFunc(ctx, func() { st.Reset() })}
	if err := writeValue(st, q); err != nil {
		op.stop()
		st.Reset()
		return nil, op.err(err)
	}
	return op, nil
}

func (o *operation) err(err error) error {
	if o.ctx.Err() != nil {
		return o.ctx.Err()
	}
	if err != nil {
		select {
		case <-o.client.Done():
			return fmt.Errorf("%w: %w", m.ErrOffline, err)
		default:
		}
	}
	return err
}

func (o *operation) finish() {
	o.stop()
	o.Stream.Close()
}

func call[T any](ctx context.Context, c *machineAPI, q request) (T, error) {
	var result T
	op, err := c.begin(ctx, q)
	if err != nil {
		return result, err
	}
	defer op.finish()
	err = readValue(op, &result)
	return result, op.err(err)
}

func (c *machineAPI) action(ctx context.Context, q request) error {
	_, err := call[struct{}](ctx, c, q)
	return err
}

// One frame per item keeps large directory listings out of a single response frame.
func list[T any](ctx context.Context, c *machineAPI, q request) ([]T, error) {
	op, err := c.begin(ctx, q)
	if err != nil {
		return nil, err
	}
	defer op.finish()
	items := make([]T, 0)
	var reader frameReader
	for {
		kind, data, err := reader.reply(op)
		if err = op.err(err); err != nil {
			return nil, err
		}
		if kind == endFrame {
			return items, nil
		}
		if kind != valueFrame {
			return nil, invalid("expected list item")
		}
		var item T
		if err := decode(data, &item); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
}

func (c *machineAPI) command(ctx context.Context, q request, id m.CommandID) (m.Command, error) {
	cmd, err := call[m.Command](ctx, c, q)
	if err != nil {
		return m.Command{}, err
	}
	if cmd.ID != id {
		return m.Command{}, invalid("command ID mismatch")
	}
	return cmd, cmd.Validate()
}

func (c *machineAPI) Bash(ctx context.Context, script string, opts m.RunOptions) (m.Command, error) {
	if err := m.ValidateBash(script, opts); err != nil {
		return m.Command{}, err
	}
	return c.command(ctx, request{Op: "bash", Program: script, Run: opts}, opts.ID)
}

func (c *machineAPI) Exec(ctx context.Context, program string, args []string, opts m.RunOptions) (m.Command, error) {
	if err := m.ValidateExec(program, args, opts); err != nil {
		return m.Command{}, err
	}
	return c.command(ctx, request{Op: "exec", Program: program, Args: args, Run: opts}, opts.ID)
}

func (c *machineAPI) WaitCommand(ctx context.Context, id m.CommandID, wait time.Duration) (m.Command, error) {
	return c.command(ctx, request{Op: "wait", ID: id, Wait: wait}, id)
}

func (c *machineAPI) StopCommand(ctx context.Context, id m.CommandID) error {
	return c.action(ctx, request{Op: "stop", ID: id})
}

func (c *machineAPI) ForgetCommand(ctx context.Context, id m.CommandID) error {
	return c.action(ctx, request{Op: "forget", ID: id})
}

func (c *machineAPI) Stat(ctx context.Context, path string) (m.FileInfo, error) {
	return call[m.FileInfo](ctx, c, request{Op: "stat", Path: path})
}
func (c *machineAPI) ReadDir(ctx context.Context, path string) ([]m.FileInfo, error) {
	return list[m.FileInfo](ctx, c, request{Op: "dir", Path: path})
}
func (c *machineAPI) Mkdir(ctx context.Context, path string) error {
	return c.action(ctx, request{Op: "mkdir", Path: path})
}
func (c *machineAPI) Rename(ctx context.Context, from, to string) error {
	return c.action(ctx, request{Op: "rename", Path: from, To: to})
}
func (c *machineAPI) Remove(ctx context.Context, path string) error {
	return c.action(ctx, request{Op: "remove", Path: path})
}
func (c *machineAPI) ListPorts(ctx context.Context) ([]m.Port, error) {
	return list[m.Port](ctx, c, request{Op: "ports"})
}

func (c *machineAPI) DialLoopback(ctx context.Context, port uint16) (net.Conn, error) {
	if err := m.ValidatePort(port); err != nil {
		return nil, err
	}
	op, err := c.connect(ctx, request{Op: "dial", Port: port}, &struct{}{})
	if err != nil {
		return nil, err
	}
	return op.Stream, nil
}

func (c *machineAPI) connect(ctx context.Context, q request, initial any) (*operation, error) {
	op, err := c.begin(ctx, q)
	if err != nil {
		return nil, err
	}
	err = readValue(op, initial)
	op.stop()
	if err = op.err(err); err != nil {
		op.Reset()
		return nil, err
	}
	return op, nil
}
