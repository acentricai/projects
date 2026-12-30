//go:build darwin || linux

package daemon

import (
	"bytes"
	"context"
	"io"
	"time"

	"github.com/creack/pty"

	machines "github.com/acentricai/projects/internal/link"
)

const (
	scrollbackBytes = 256 << 10
	maxPendingBytes = 4 << 20
)

// scrollBuffer retains the last scrollbackBytes in a ring without repeated
// reallocations once full.
type scrollBuffer struct {
	buf []byte
	pos int // oldest byte once full, otherwise zero
}

func (b *scrollBuffer) write(p []byte) {
	// Grow lazily for quiet sessions, then overwrite only the oldest bytes.
	if room := scrollbackBytes - len(b.buf); room > 0 {
		n := min(room, len(p))
		b.buf = append(b.buf, p[:n]...)
		p = p[n:]
	}
	for len(p) > 0 {
		n := copy(b.buf[b.pos:], p)
		b.pos = (b.pos + n) % scrollbackBytes
		p = p[n:]
	}
}

func (b *scrollBuffer) writeTo(dst *bytes.Buffer) {
	dst.Grow(len(b.buf))
	dst.Write(b.buf[b.pos:])
	dst.Write(b.buf[:b.pos])
}

// All attachment state is guarded by the session mutex. The PTY keeps
// draining even when no one is attached or the reader stops consuming data.
type attachment struct {
	s        *session
	pending  bytes.Buffer
	detached chan struct{}
}

func (s *session) attach() *attachment {
	if s.current != nil {
		s.current.detach()
	}
	a := &attachment{s: s, detached: make(chan struct{})}
	s.scroll.writeTo(&a.pending)
	s.current = a
	s.info.Attached = true
	return a
}

func (a *attachment) detach() {
	s := a.s
	if s.current != a {
		return
	}
	s.current = nil
	s.info.Attached = false
	a.pending = bytes.Buffer{}
	close(a.detached)
	s.ready.Broadcast()
	// Interrupt a blocked write without closing the session's PTY.
	_ = s.master.SetWriteDeadline(time.Now())
}

func (a *attachment) Close() error {
	s := a.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.exited {
		a.detach()
	}
	return nil
}

func (a *attachment) Info() machines.TerminalInfo {
	s := a.s
	s.mu.Lock()
	defer s.mu.Unlock()
	info := s.info
	info.Attached = s.current == a && !s.exited
	return info
}

func (s *session) readOutput() {
	buf := make([]byte, 32<<10)
	for {
		n, err := s.master.Read(buf)
		if n > 0 {
			s.mu.Lock()
			s.scroll.write(buf[:n])
			if a := s.current; a != nil {
				if a.pending.Len()+n > maxPendingBytes {
					a.detach()
				} else {
					a.pending.Write(buf[:n])
					s.ready.Broadcast()
				}
			}
			s.mu.Unlock()
		}
		if err != nil {
			return // EOF on macOS, EIO on Linux when the slave closes.
		}
	}
}

func (a *attachment) Read(p []byte) (int, error) {
	s := a.s
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		switch {
		case s.current != a:
			return 0, machines.ErrDetached
		case a.pending.Len() != 0 || len(p) == 0:
			return a.pending.Read(p)
		case s.exited:
			return 0, io.EOF
		}
		s.ready.Wait()
	}
}

func (a *attachment) Write(p []byte) (int, error) {
	s := a.s
	// Only the current writer may reset a deadline set by detach. Never
	// hold the session mutex across a potentially blocking PTY write.
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	if s.current != a {
		s.mu.Unlock()
		return 0, machines.ErrDetached
	}
	if s.stopping {
		s.mu.Unlock()
		return 0, io.ErrClosedPipe
	}
	err := s.master.SetWriteDeadline(time.Time{})
	s.mu.Unlock()
	if err != nil {
		return 0, err
	}
	n, err := s.master.Write(p)
	if err != nil {
		select {
		case <-a.detached:
			return n, machines.ErrDetached
		default:
		}
	}
	return n, err
}

func (a *attachment) Resize(ctx context.Context, size machines.TerminalSize) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := size.Validate(); err != nil {
		return err
	}
	s := a.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current != a {
		return machines.ErrDetached
	}
	if s.stopping {
		return io.ErrClosedPipe
	}
	if err := pty.Setsize(s.master, &pty.Winsize{Cols: size.Cols, Rows: size.Rows}); err != nil {
		return err
	}
	s.info.Size = size
	return nil
}

func (a *attachment) Wait(ctx context.Context) (int, error) {
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-a.detached:
		return 0, machines.ErrDetached
	case <-a.s.done:
		// The shell may have exited after this attachment was replaced.
		select {
		case <-a.detached:
			return 0, machines.ErrDetached
		default:
			return a.s.code, nil
		}
	}
}
