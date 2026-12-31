package remote

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"sync"
	"time"

	m "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/transport"
)

// closeLimit is how long a Host may take to accept the last input.
const closeLimit = 2 * time.Second

// A terminal ID survives reattachment. A handle belongs to exactly one
// attachment on this session. Late input can't reach a replacement.
type attachment struct {
	Handle string
	Info   m.TerminalInfo
}

func (s *server) attach(ctx context.Context, st transport.Stream, q request) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	opened := make(chan m.Terminal, 1)
	defer close(opened)
	go func() { takeInput(st, opened); cancel() }()
	var term m.Terminal
	var err error
	if q.Op == "openTerminal" {
		term, err = s.host.OpenTerminal(ctx, q.Options)
	} else {
		term, err = s.host.AttachTerminal(ctx, q.Terminal)
	}
	if err != nil {
		return err
	}
	handle := rand.Text()
	s.mu.Lock()
	s.attachments[handle] = term
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.attachments, handle)
		s.mu.Unlock()
		term.Close()
	}()
	stop := context.AfterFunc(ctx, func() { term.Close() })
	defer stop()
	opened <- term
	if err := writeValue(st, attachment{handle, term.Info()}); err != nil {
		return err
	}
	if err := sendChunks(ctx, st, term); err != nil {
		return err
	}
	code, err := term.Wait(ctx)
	return respond(st, code, err)
}

// takeInput takes input and sizes in the order in which they come, without an answer,
// so that typing does not wait for the network. It returns when the client has left. A
// Core that knows only version 1 of the protocol sends nothing here, but uses control.
func takeInput(st transport.Stream, opened <-chan m.Terminal) {
	var term m.Terminal
	var reader frameReader
	for {
		kind, data, err := reader.read(st)
		if err != nil {
			return
		}
		if term == nil {
			if term = <-opened; term == nil {
				return
			}
		}
		// If the terminal takes no more, its output says why, such as with an exit code.
		switch kind {
		case dataFrame:
			_, _ = term.Write(data)
		case valueFrame:
			var size m.TerminalSize
			if decode(data, &size) == nil {
				_ = term.Resize(context.Background(), size)
			}
		default:
			return
		}
	}
}

func (s *server) control(ctx context.Context, st transport.Stream, q request) error {
	s.mu.Lock()
	term := s.attachments[q.Handle]
	s.mu.Unlock()
	if q.Op == "detach" {
		if term != nil {
			if err := term.Close(); err != nil {
				return err
			}
		}
		return writeValue(st, struct{}{})
	}
	if term == nil {
		return m.ErrDetached
	}
	if q.Op == "resize" {
		return respond(st, struct{}{}, term.Resize(ctx, q.Size))
	}
	if len(q.Input) > chunkSize {
		return invalid("terminal input too large")
	}
	n, err := term.Write(q.Input)
	return respond(st, n, err)
}

func (c *machineAPI) ListTerminals(ctx context.Context) ([]m.TerminalInfo, error) {
	return list[m.TerminalInfo](ctx, c, request{Op: "terminals"})
}
func (c *machineAPI) OpenTerminal(ctx context.Context, opts m.TerminalOptions) (m.Terminal, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	return c.attach(ctx, request{Op: "openTerminal", Options: opts})
}
func (c *machineAPI) AttachTerminal(ctx context.Context, id m.TerminalID) (m.Terminal, error) {
	return c.attach(ctx, request{Op: "attachTerminal", Terminal: id})
}
func (c *machineAPI) CloseTerminal(ctx context.Context, id m.TerminalID) error {
	return c.action(ctx, request{Op: "closeTerminal", Terminal: id})
}

func (c *machineAPI) attach(ctx context.Context, q request) (m.Terminal, error) {
	var a attachment
	op, err := c.connect(ctx, q, &a)
	if err != nil {
		return nil, err
	}
	if a.Handle == "" || a.Info.ID.Validate() != nil || a.Info.Size.Validate() != nil || (q.Terminal != "" && a.Info.ID != q.Terminal) {
		op.Reset()
		return nil, invalid("invalid terminal attachment")
	}
	t := &terminal{client: op.client, stream: op.Stream, handle: a.Handle, info: a.Info, done: make(chan struct{}), left: make(chan struct{})}
	t.direct = op.client.session.HostProtocol() >= 2
	t.ready = sync.NewCond(&t.mu)
	go t.receive()
	return t, nil
}

// Drain output independently of Wait, with the same unread limit as the
// local daemon. On overflow detach this reader and leave the PTY running.
type terminal struct {
	client  *Client
	stream  transport.Stream
	handle  string
	direct  bool          // The Host takes input on the stream. See takeInput.
	done    chan struct{} // Closed with ended.
	left    chan struct{} // Closed when the Host sends nothing more.
	writeMu sync.Mutex
	mu      sync.Mutex
	ready   *sync.Cond
	info    m.TerminalInfo
	pending bytes.Buffer
	ended   bool
	code    int
	err     error
}

func (t *terminal) finish(code int, err error) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ended {
		return false
	}
	t.ended = true
	t.code, t.err = code, err
	t.info.Attached = false
	if errors.Is(err, m.ErrDetached) {
		t.pending = bytes.Buffer{}
	}
	close(t.done)
	t.ready.Broadcast()
	return true
}

func (t *terminal) receive() {
	defer close(t.left)
	defer t.stream.Close()
	var reader frameReader
	for {
		kind, data, err := reader.reply(t.stream)
		if err != nil {
			select {
			case <-t.client.Done():
				err = m.ErrOffline
			default:
			}
			t.finish(0, err)
			return
		}
		switch kind {
		case dataFrame:
			t.mu.Lock()
			if t.ended { // Closed here. The Host may still take input.
				t.mu.Unlock()
				continue
			}
			if t.pending.Len()+len(data) > 4<<20 {
				t.mu.Unlock()
				t.finish(0, m.ErrDetached)
				t.stream.Reset()
				return
			}
			t.pending.Write(data)
			t.ready.Broadcast()
			t.mu.Unlock()
		case valueFrame:
			var code int
			err := decode(data, &code)
			t.finish(code, err)
			return
		default:
			t.finish(0, invalid("invalid terminal response"))
			return
		}
	}
}

func (t *terminal) Info() m.TerminalInfo {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.info
}

func (t *terminal) Wait(ctx context.Context) (int, error) {
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-t.done:
		return t.code, t.err
	}
}

func (t *terminal) Read(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for t.pending.Len() == 0 && !t.ended && len(p) != 0 {
		t.ready.Wait()
	}
	if t.pending.Len() == 0 && t.err != nil {
		return 0, t.err
	}
	return t.pending.Read(p)
}

func (t *terminal) writable() error {
	select {
	case <-t.done:
		if t.err != nil {
			return t.err
		}
		return io.ErrClosedPipe
	default:
		return nil
	}
}

func (t *terminal) Write(p []byte) (int, error) {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	written := 0
	for len(p) > 0 {
		if err := t.writable(); err != nil {
			return written, err
		}
		chunk := p[:min(len(p), chunkSize)]
		if t.direct {
			if err := writeFrame(t.stream, dataFrame, chunk); err != nil {
				return written, t.lost(err)
			}
			written += len(chunk)
			p = p[len(chunk):]
			continue
		}
		n, err := call[int](context.Background(), &t.client.machineAPI, request{Op: "input", Handle: t.handle, Input: chunk})
		if err != nil {
			return written, err
		}
		if n != len(chunk) {
			return written, io.ErrShortWrite
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

// lost says why the stream takes no more.
func (t *terminal) lost(err error) error {
	if ended := t.writable(); ended != nil {
		return ended
	}
	select {
	case <-t.client.Done():
		return m.ErrOffline
	default:
		return err
	}
}

func (t *terminal) Resize(ctx context.Context, size m.TerminalSize) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := t.writable(); err != nil {
		return err
	}
	if err := size.Validate(); err != nil {
		return err
	}
	if t.direct {
		t.writeMu.Lock()
		err := writeValue(t.stream, size)
		t.writeMu.Unlock()
		if err != nil {
			return t.lost(err)
		}
	} else if err := t.client.action(ctx, request{Op: "resize", Handle: t.handle, Size: size}); err != nil {
		return err
	}
	t.mu.Lock()
	t.info.Size = size
	t.mu.Unlock()
	return nil
}

func (t *terminal) Close() error {
	if !t.finish(0, m.ErrDetached) {
		return nil
	}
	// What was written before still arrives, unless a program there does not read it.
	if t.direct && t.writeMu.TryLock() {
		err := t.stream.CloseWrite()
		t.writeMu.Unlock()
		if err == nil {
			select {
			case <-t.left:
				return nil
			case <-time.After(closeLimit):
			}
		}
	}
	t.stream.Reset()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return t.client.action(ctx, request{Op: "detach", Handle: t.handle})
}
