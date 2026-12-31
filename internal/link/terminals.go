package link

import (
	"context"
	"io"
	"strings"
	"time"
)

// TerminalID identifies an open PTY across client attachments.
type TerminalID string

// Validate checks the session identifier.
func (id TerminalID) Validate() error {
	return validateID("terminal ID", string(id))
}

// Terminals manages interactive PTYs. Sessions outlive a disconnected client
// but end when their daemon exits. One attachment controls a session at a time.
type Terminals interface {
	ListTerminals(ctx context.Context) ([]TerminalInfo, error)
	OpenTerminal(ctx context.Context, opts TerminalOptions) (Terminal, error)
	// AttachTerminal replaces the previous attachment and replays bounded
	// scrollback before live bytes.
	AttachTerminal(ctx context.Context, id TerminalID) (Terminal, error)
	// CloseTerminal ends the shell, even if nobody is attached.
	CloseTerminal(ctx context.Context, id TerminalID) error
}

// TerminalOptions describes the initial process and PTY.
type TerminalOptions struct {
	Command string // Empty starts the user's login shell. Otherwise run bash -c.
	Cwd     string
	Env     map[string]string
	Size    TerminalSize // Zero defaults to 80 columns by 24 rows.
}

// Validate checks a new PTY request, allowing the default initial size.
func (o TerminalOptions) Validate() error {
	if strings.ContainsRune(o.Command, 0) {
		return invalid("terminal command", "cannot contain NUL")
	}
	if err := o.InitialSize().Validate(); err != nil {
		return err
	}
	return validateProcess(o.Cwd, o.Env)
}

// InitialSize applies the default only when both dimensions are omitted.
func (o TerminalOptions) InitialSize() TerminalSize {
	if o.Size == (TerminalSize{}) {
		return TerminalSize{Cols: 80, Rows: 24}
	}
	return o.Size
}

// TerminalSize is measured in character cells.
type TerminalSize struct {
	Cols, Rows uint16
}

// Validate checks actual PTY dimensions, including resize requests.
func (s TerminalSize) Validate() error {
	if s.Cols == 0 || s.Rows == 0 {
		return invalid("terminal dimensions", "must both be positive")
	}
	return nil
}

// TerminalInfo describes a session, independent of its current attachment.
type TerminalInfo struct {
	ID        TerminalID
	Cwd       string
	Size      TerminalSize
	StartedAt time.Time
	Attached  bool
}

// Terminal is a live attachment. Read and Write carry raw terminal bytes.
// Close detaches and unblocks pending I/O, leaving the session running. Write and
// Resize keep their order. They may return before the machine has it, and then Read
// and Wait say if it was lost.
type Terminal interface {
	io.ReadWriteCloser
	Info() TerminalInfo
	Resize(ctx context.Context, size TerminalSize) error
	// Wait reports the shell's exit code or ErrDetached if detached first.
	Wait(ctx context.Context) (int, error)
}
