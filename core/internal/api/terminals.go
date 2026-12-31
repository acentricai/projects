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
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/internal/link"
)

const (
	openLimit    = 10 * time.Second // For the client to say what it wants.
	writeLimit   = 30 * time.Second // For a client that does not read, such as a phone that sleeps.
	leaveLimit   = 5 * time.Second  // For the Machine to take the last input of a client that has left.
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
	reply(w, r, nil, ws.use(r, "", func(a access) error {
		ctx, cancel := context.WithTimeout(a.Context, machineLimit)
		defer cancel()
		t := link.TerminalID(r.PathValue("terminal"))
		if err := t.Validate(); err != nil {
			return err
		}
		if err := a.Machine.CloseTerminal(ctx, t); !errors.Is(err, link.ErrNotFound) {
			return err
		}
		return nil
	}))
}

// terminal accepts the WebSocket, reads the opening message and says in the close
// frame why it ended. Browsers cannot see an HTTP error in its place.
func (ws *workspace) terminal(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept has answered.
	}
	defer conn.CloseNow()
	conn.SetReadLimit(maxInput)
	ctx, cancel := context.WithTimeout(r.Context(), openLimit)
	kind, data, err := conn.Read(ctx)
	cancel()
	if err != nil {
		return
	}
	var open api.TerminalOpen
	size := func() link.TerminalSize { return link.TerminalSize{Cols: open.Cols, Rows: open.Rows} }
	end := api.TerminalInvalid
	if kind == websocket.MessageText && json.Unmarshal(data, &open, json.RejectUnknownMembers(true)) == nil && size().Validate() == nil {
		err := ws.use(r, "", func(a access) error {
			c := &terminalClient{conn, r.Context()}
			end = c.run(a.Context, a.Machine, link.TerminalID(open.ID), link.TerminalOptions{Cwd: a.Cwd, Size: size()})
			return nil
		})
		switch {
		case errors.Is(err, errReassigned):
			end = api.TerminalReassigned
		case errors.Is(err, problem.Busy):
			end = api.TerminalBusy
		case err != nil:
			end = api.TerminalUnavailable
		}
	}
	if end != "" {
		_ = conn.Close(websocket.StatusNormalClosure, string(end))
	}
}

// terminalClient is the WebSocket of someone who uses a terminal.
type terminalClient struct {
	conn *websocket.Conn
	ctx  context.Context // Of the request. Cancelling a read or write drops the connection.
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
	go c.input(ctx, cancel, term)

	buf := make([]byte, outputBuffer)
	for {
		n, err := term.Read(buf)
		if n > 0 && c.write(websocket.MessageBinary, buf[:n]) != nil {
			// The client has left. Its last input is perhaps still on the way.
			select {
			case <-ctx.Done():
			case <-time.After(leaveLimit):
			}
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
		case (cause == nil || errors.Is(cause, link.ErrDetached)) && errors.Is(err, link.ErrDetached):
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
	if err != nil {
		return nil, err
	}
	if err := term.Resize(ctx, opts.Size); err != nil {
		term.Close()
		return nil, err
	}
	return term, nil
}

// typed is what a client sends to a terminal: input, or a new size if there is none.
type typed struct {
	input []byte
	size  link.TerminalSize
}

// input carries input to the terminal, and cancels with the reason when there is no
// more. What was sent before the client left still goes to the terminal.
func (c *terminalClient) input(ctx context.Context, cancel context.CancelCauseFunc, term link.Terminal) {
	arrived, next := make(chan typed), make(chan typed)
	var end error
	go func() {
		end = c.receive(ctx, arrived)
		close(arrived)
		select {
		case <-ctx.Done():
		case <-time.After(leaveLimit):
			cancel(end)
		}
	}()
	go collect(ctx, arrived, next)
	for t := range next {
		var err error
		if t.input != nil {
			_, err = term.Write(t.input)
		} else {
			err = term.Resize(ctx, t.size)
		}
		if err != nil {
			cancel(err)
			return
		}
	}
	if ctx.Err() == nil {
		cancel(end)
	}
}

// receive reads what the client sends and returns why there is no more.
func (c *terminalClient) receive(ctx context.Context, to chan<- typed) error {
	for {
		// Not with ctx, which would drop the connection before the close frame.
		kind, data, err := c.conn.Read(c.ctx)
		if err != nil {
			return errLeft
		}
		t := typed{input: data}
		if kind != websocket.MessageBinary {
			var m api.TerminalResize
			err := json.Unmarshal(data, &m, json.RejectUnknownMembers(true))
			t = typed{size: link.TerminalSize{Cols: m.Cols, Rows: m.Rows}}
			if err != nil || m.Type != "resize" || t.size.Validate() != nil {
				return errMessage
			}
		} else if len(data) == 0 {
			continue
		}
		select {
		case to <- t:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// collect passes everything on in its order. A write to a Machine far away can take a
// while. What arrives meanwhile is joined, so that nothing waits longer than for the
// write under way. Of several sizes in a row, only the last matters.
func collect(ctx context.Context, from <-chan typed, to chan<- typed) {
	defer close(to)
	var waiting []typed
	bytes := 0
	for from != nil || len(waiting) > 0 {
		in := from
		if bytes >= maxInput {
			in = nil
		}
		var out chan<- typed
		var first typed
		if len(waiting) > 0 {
			out, first = to, waiting[0]
		}
		select {
		case <-ctx.Done():
			return
		case out <- first:
			waiting = waiting[1:]
			bytes -= len(first.input)
		case t, ok := <-in:
			if !ok {
				from = nil
				continue
			}
			bytes += len(t.input)
			last := len(waiting) - 1
			switch {
			case last < 0 || (waiting[last].input == nil) != (t.input == nil):
				waiting = append(waiting, t)
			case t.input == nil:
				waiting[last] = t
			default:
				waiting[last].input = append(waiting[last].input, t.input...)
			}
		}
	}
}
