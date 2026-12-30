package api

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/coder/websocket"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/internal/link"
)

const (
	// For the client to say what it wants.
	openLimit         = 10 * time.Second
	operatorOpenLimit = 15 * time.Second

	writeLimit   = 30 * time.Second // For a client that does not read, such as a phone that sleeps.
	maxInput     = 1 << 20
	outputBuffer = 32 << 10
)

func (ws *workspace) terminals(w http.ResponseWriter, r *http.Request) {
	out := []api.Terminal{}
	err := ws.use(r, "", func(a access) error {
		ctx, cancel := context.WithTimeout(a.Context, machineLimit)
		defer cancel()
		list, err := a.Machine.ListTerminals(ctx)
		for _, t := range list {
			out = append(out, api.Terminal{ID: string(t.ID), Attached: t.Attached})
		}
		return err
	})
	reply(w, r, out, err)
}

// closeTerminal succeeds if the terminal is gone already.
func (ws *workspace) closeTerminal(w http.ResponseWriter, r *http.Request) {
	reply(w, r, nil, ws.use(r, "", func(a access) error { return closeTerminal(a.Context, a.Lease, r) }))
}

func closeTerminal(ctx context.Context, l machines.Lease, r *http.Request) error {
	ctx, cancel := context.WithTimeout(ctx, machineLimit)
	defer cancel()
	t := link.TerminalID(r.PathValue("terminal"))
	if err := t.Validate(); err != nil {
		return err
	}
	if err := l.Machine.CloseTerminal(ctx, t); !errors.Is(err, link.ErrNotFound) {
		return err
	}
	return nil
}

func (ws *workspace) terminal(w http.ResponseWriter, r *http.Request) {
	serveTerminal(w, r, openLimit, func(c *terminalClient, open api.TerminalOpen) (api.TerminalEnd, error) {
		size := link.TerminalSize{Cols: open.Cols, Rows: open.Rows}
		if size.Validate() != nil {
			return api.TerminalInvalid, nil
		}
		var end api.TerminalEnd
		err := ws.use(r, "", func(a access) error {
			end = c.run(a.Context, a.Machine, link.TerminalID(open.ID), link.TerminalOptions{Cwd: a.Cwd, Size: size})
			return nil
		})
		return end, err
	})
}

// MachineTerminals serves the terminals of any Machine to an operator.
func MachineTerminals(m *machines.Service) Handlers {
	use := func(r *http.Request, f func(machines.Lease) error) error {
		machine, err := id.Parse[id.Machine](r.PathValue("machine"))
		if err != nil {
			return err
		}
		lease, err := m.Acquire(r.Context(), machine)
		if err != nil {
			return err
		}
		defer lease.Release()
		return f(lease)
	}
	return Handlers{
		"GET /v1/machines/{machine}/terminals": func(w http.ResponseWriter, r *http.Request) {
			out := []api.MachineTerminal{}
			err := use(r, func(l machines.Lease) error {
				list, err := l.Machine.ListTerminals(r.Context())
				for _, t := range list {
					out = append(out, api.MachineTerminal{ID: string(t.ID), Attached: t.Attached, Cwd: t.Cwd,
						Cols: t.Size.Cols, Rows: t.Size.Rows, StartedAt: t.StartedAt})
				}
				return err
			})
			reply(w, r, out, err)
		},
		"DELETE /v1/machines/{machine}/terminals/{terminal}": func(w http.ResponseWriter, r *http.Request) {
			reply(w, r, nil, use(r, func(l machines.Lease) error { return closeTerminal(r.Context(), l, r) }))
		},
		"GET /v1/machines/{machine}/terminal": func(w http.ResponseWriter, r *http.Request) {
			serveTerminal(w, r, operatorOpenLimit, func(c *terminalClient, open api.OpenMachineTerminal) (api.TerminalEnd, error) {
				opts := link.TerminalOptions{Command: open.Command, Cwd: open.Cwd, Env: open.Env, Size: link.TerminalSize{Cols: open.Cols, Rows: open.Rows}}
				if opts.Validate() != nil {
					return api.TerminalInvalid, nil
				}
				var t link.TerminalID
				if open.ID != nil {
					t = link.TerminalID(*open.ID)
					if t.Validate() != nil || open.Command != "" || open.Cwd != "" || open.Env != nil || opts.Size != (link.TerminalSize{}) {
						return api.TerminalInvalid, nil
					}
				}
				var end api.TerminalEnd
				err := use(r, func(l machines.Lease) error {
					end = c.run(r.Context(), l.Machine, t, opts)
					return nil
				})
				return end, err
			})
		},
	}
}

// terminalClient is the WebSocket of someone who uses a terminal.
type terminalClient struct {
	conn *websocket.Conn
	ctx  context.Context // Of the request. Cancelling a read or write drops the connection.
}

// serveTerminal accepts the WebSocket, reads the opening message and says in the
// close frame why it ended. Browsers cannot see an HTTP error in its place.
func serveTerminal[T any](w http.ResponseWriter, r *http.Request, limit time.Duration, run func(*terminalClient, T) (api.TerminalEnd, error)) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept has answered.
	}
	defer conn.CloseNow()
	conn.SetReadLimit(maxInput)
	c := &terminalClient{conn, r.Context()}
	ctx, cancel := context.WithTimeout(c.ctx, limit)
	kind, data, err := conn.Read(ctx)
	cancel()
	if err != nil {
		return
	}
	var open T
	end := api.TerminalInvalid
	if kind == websocket.MessageText && json.Unmarshal(data, &open, json.RejectUnknownMembers(true)) == nil {
		if end, err = run(c, open); err != nil {
			end = api.TerminalUnavailable
			switch {
			case errors.Is(err, errReassigned):
				end = api.TerminalReassigned
			case errors.Is(err, problem.Busy):
				end = api.TerminalBusy
			}
		}
	}
	if end != "" {
		_ = conn.Close(websocket.StatusNormalClosure, string(end))
	}
}

func (c *terminalClient) write(kind websocket.MessageType, data []byte) error {
	ctx, cancel := context.WithTimeout(c.ctx, writeLimit)
	defer cancel()
	return c.conn.Write(ctx, kind, data)
}

func (c *terminalClient) send(m api.TerminalMessage) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return c.write(websocket.MessageText, data)
}

var (
	errLeft    = errors.New("the client has left")
	errMessage = errors.New("not a message for a terminal")
)

// run opens a terminal, or connects to the one with the ID, and carries bytes both
// ways until one side ends or ctx does. The shell keeps running, unless it has
// ended itself. The result is empty if the client has left.
func (c *terminalClient) run(ctx context.Context, m link.Machine, t link.TerminalID, opts link.TerminalOptions) api.TerminalEnd {
	term, err := openTerminal(ctx, m, t, opts)
	switch {
	case errors.Is(context.Cause(ctx), errReassigned):
		if err == nil {
			term.Close()
		}
		return api.TerminalReassigned
	case errors.Is(err, link.ErrNotFound):
		return api.TerminalGone
	case err != nil:
		return api.TerminalUnavailable
	}
	defer term.Close()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer context.AfterFunc(ctx, func() { term.Close() })() // Ends Read below.
	if c.send(api.TerminalMessage{Type: api.TerminalReady, ID: string(term.Info().ID)}) != nil {
		return ""
	}
	go func() { cancel(c.input(ctx, term)) }()

	buf := make([]byte, outputBuffer)
	for {
		n, err := term.Read(buf)
		if n > 0 && c.write(websocket.MessageBinary, buf[:n]) != nil {
			return ""
		}
		if err == nil {
			continue
		}
		if errors.Is(err, io.EOF) {
			code, err := term.Wait(c.ctx)
			if err != nil {
				return api.TerminalDisconnected
			}
			if c.send(api.TerminalMessage{Type: api.TerminalExit, Code: code}) != nil {
				return ""
			}
			return api.TerminalExited
		}
		switch cause := context.Cause(ctx); {
		case errors.Is(cause, errReassigned):
			return api.TerminalReassigned
		case errors.Is(cause, errMessage):
			return api.TerminalInvalid
		case errors.Is(cause, errLeft), c.ctx.Err() != nil:
			return ""
		case cause == nil && errors.Is(err, link.ErrDetached):
			return api.TerminalDetached
		}
		return api.TerminalDisconnected
	}
}

func openTerminal(ctx context.Context, m link.Machine, t link.TerminalID, opts link.TerminalOptions) (link.Terminal, error) {
	ctx, cancel := context.WithTimeout(ctx, machineLimit)
	defer cancel()
	if t == "" {
		return m.OpenTerminal(ctx, opts)
	}
	term, err := m.AttachTerminal(ctx, t)
	if err != nil || opts.Size == (link.TerminalSize{}) {
		return term, err
	}
	if err := term.Resize(ctx, opts.Size); err != nil {
		term.Close()
		return nil, err
	}
	return term, nil
}

// input carries input to the terminal and returns why there is no more.
func (c *terminalClient) input(ctx context.Context, term link.Terminal) error {
	for {
		// Not with ctx, which would drop the connection before the close frame.
		kind, data, err := c.conn.Read(c.ctx)
		if err != nil {
			return errLeft
		}
		if kind == websocket.MessageBinary {
			if _, err := term.Write(data); err != nil {
				return err
			}
			continue
		}
		var m api.TerminalResize
		size := func() link.TerminalSize { return link.TerminalSize{Cols: m.Cols, Rows: m.Rows} }
		if json.Unmarshal(data, &m, json.RejectUnknownMembers(true)) != nil || m.Type != "resize" || size().Validate() != nil {
			return errMessage
		}
		if err := term.Resize(ctx, size()); err != nil {
			return err
		}
	}
}
