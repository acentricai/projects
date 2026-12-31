package link

import (
	"context"
	"io"
	"strings"
	"time"
)

// CommandID identifies a single execution on one machine, across reconnects.
type CommandID string

// Validate checks an opaque command key. IDs must never be used as file paths.
func (id CommandID) Validate() error {
	return validateID("command ID", string(id))
}

// Command output limits are in bytes, across stdout and stderr.
const (
	MaxTailBytes   = 16 << 10
	MaxOutputBytes = 256 << 20
)

// FilesDirEnv names the variable that holds a command's private files
// directory. Regular files left there when the command ends are listed in
// its result, at most MaxCommandFiles of them. Read them with Files.
const (
	FilesDirEnv     = "TOOLS_FILES_DIR"
	MaxCommandFiles = 1000
)

// Optional defaults for the command's Git config, below any settings on the
// Machine. Older Hosts pass these variables through without using them.
const (
	GitNameEnv  = "PROJECT_GIT_NAME"
	GitEmailEnv = "PROJECT_GIT_EMAIL"
)

// Commands runs non-interactive processes. An accepted command runs independently
// of its caller and survives connection loss and client or daemon restarts. A canceled
// request stops waiting. Use StopCommand to request termination.
type Commands interface {
	// Bash runs bash -c with script. Exec passes args directly to program.
	Bash(ctx context.Context, script string, opts RunOptions) (Command, error)
	Exec(ctx context.Context, program string, args []string, opts RunOptions) (Command, error)

	// WaitCommand returns the latest state after at most wait. Zero polls.
	// A wait expiring returns a snapshot with no error.
	WaitCommand(ctx context.Context, id CommandID, wait time.Duration) (Command, error)
	// StopCommand requests a process-group stop, queued if disconnected.
	// Repeating a stop is safe. WaitCommand reports the final outcome.
	StopCommand(ctx context.Context, id CommandID) error
	// ForgetCommand removes a finished command's record, output and files.
	// A running command returns ErrConflict. Stop it and wait for it first.
	// The host also forgets a command some time after it finishes.
	ForgetCommand(ctx context.Context, id CommandID) error

	// OpenOutput reads from a byte offset in the chosen stream. With Follow,
	// it waits for new bytes until the command ends. Otherwise it reads to the
	// end of the snapshot taken at open. After a disconnect, reopen
	// at offset + bytes read. Closing the reader never stops the command.
	OpenOutput(ctx context.Context, id CommandID, opts OutputOptions) (io.ReadCloser, error)
}

// RunOptions applies to both shell scripts and direct executable invocations.
type RunOptions struct {
	// ID is a required caller-chosen key unique on this machine. While its
	// record exists, retrying the same execution returns its current state.
	// Wait may vary. Conflicting reuse returns ErrConflict.
	ID      CommandID
	Cwd     string            // Defaults to the machine user's home.
	Env     map[string]string // Overrides for this invocation only.
	Stdin   []byte            // Delivered once, followed by EOF.
	Wait    time.Duration     // Zero returns immediately after acceptance.
	Timeout time.Duration     // Zero leaves runtime unlimited.
}

// Validate checks the shared options. Stdin can contain arbitrary bytes.
func (o RunOptions) Validate() error {
	if err := o.ID.Validate(); err != nil {
		return err
	}
	if o.Wait < 0 || o.Timeout < 0 {
		return invalid("wait and timeout", "must be nonnegative")
	}
	return validateProcess(o.Cwd, o.Env)
}

// ValidateBash checks a Bash request without parsing the shell language.
func ValidateBash(script string, opts RunOptions) error {
	if strings.TrimSpace(script) == "" || strings.ContainsRune(script, 0) {
		return invalid("script", "must be nonblank and contain no NUL")
	}
	return opts.Validate()
}

// ValidateExec checks an Exec request. Empty arguments are passed literally.
func ValidateExec(program string, args []string, opts RunOptions) error {
	if program == "" || strings.ContainsRune(program, 0) {
		return invalid("program", "must be nonempty and contain no NUL")
	}
	for _, arg := range args {
		if strings.ContainsRune(arg, 0) {
			return invalid("argument", "cannot contain NUL")
		}
	}
	return opts.Validate()
}

// Shared by direct executions, scripts and terminals.
func validateProcess(cwd string, env map[string]string) error {
	if cwd != "" {
		if err := ValidatePath(cwd); err != nil {
			return err
		}
	}
	for name, value := range env {
		if name == "" || strings.ContainsAny(name, "=\x00") {
			return invalid("environment name", "must be nonempty and contain neither = nor NUL")
		}
		if strings.ContainsRune(value, 0) {
			return invalid("environment value", "cannot contain NUL")
		}
	}
	return nil
}

// CommandState is the last known state of a command, independent of connectivity.
type CommandState string

const (
	Starting CommandState = "starting"
	Running  CommandState = "running"
	Exited   CommandState = "exited"
	Stopped  CommandState = "stopped"
	Lost     CommandState = "lost" // The machine can no longer account for the process.
)

// Done reports whether the command has reached a final state.
func (s CommandState) Done() bool {
	return s == Exited || s == Stopped || s == Lost
}

// StopReason identifies what caused the daemon to terminate a process group.
type StopReason string

const (
	StopRequested   StopReason = "stop"
	StopTimeout     StopReason = "timeout"
	StopOutputLimit StopReason = "output"
)

// Command is a snapshot. Nonzero exit codes are reported in Result.
type Command struct {
	ID        CommandID
	State     CommandState
	StartedAt time.Time
	LogPath   string
	Result    *CommandResult // Present for exited, stopped and lost commands.
}

// CommandResult summarizes the captured output. OpenOutput reads the full log.
type CommandResult struct {
	ExitCode  *int       // Nil when no exit code is known.
	StoppedBy StopReason // Set only for Stopped.
	Duration  time.Duration
	Bytes     int64
	Lines     int64
	Tail      []byte        // Last 16 KiB of combined output, at most.
	Files     []CommandFile // What the command left in its files directory, in path order.
}

// CommandFile is a regular file in a command's files directory. It stays on
// the machine with the command's record.
type CommandFile struct {
	Path string // Absolute path on the machine.
	Size int64
}

// Validate checks a command snapshot before it is persisted or returned.
func (c Command) Validate() error {
	if err := c.ID.Validate(); err != nil {
		return err
	}
	r := c.Result
	if c.State.Done() != (r != nil) {
		return invalid("command result", "must be present exactly when the command ends")
	}
	switch c.State {
	case Starting, Running:
		return nil
	case Exited:
		if r.ExitCode == nil {
			return invalid("exited command", "requires an exit code")
		}
	case Stopped:
		switch r.StoppedBy {
		case StopRequested, StopTimeout, StopOutputLimit:
		default:
			return invalid("stopped command", "requires a known stop reason")
		}
	case Lost:
		if r.ExitCode != nil {
			return invalid("lost command", "cannot have an exit code")
		}
	default:
		return invalid("command state", "is unknown")
	}
	if c.State != Stopped && r.StoppedBy != "" {
		return invalid("stop reason", "requires a stopped command")
	}
	if r.Duration < 0 || r.Bytes < 0 || r.Lines < 0 {
		return invalid("command measurements", "must be nonnegative")
	}
	if len(r.Tail) > MaxTailBytes || int64(len(r.Tail)) > r.Bytes {
		return invalid("command tail", "exceeds the capture limit or output length")
	}
	if len(r.Files) > MaxCommandFiles {
		return invalid("command files", "exceed the listing limit")
	}
	for _, f := range r.Files {
		if !strings.HasPrefix(f.Path, "/") || f.Size < 0 {
			return invalid("command file", "requires an absolute path and a nonnegative size")
		}
	}
	return nil
}

// OutputStream selects a distinct byte sequence with its own offsets.
type OutputStream string

const (
	Combined OutputStream = "" // stdout and stderr in capture order.
	Stdout   OutputStream = "stdout"
	Stderr   OutputStream = "stderr"
)

// OutputOptions defaults to a snapshot of combined output from the beginning.
type OutputOptions struct {
	Stream OutputStream
	Offset int64
	Follow bool
}

// Validate checks the stream selection and byte offset.
func (o OutputOptions) Validate() error {
	if o.Offset < 0 {
		return invalid("output offset", "cannot be negative")
	}
	switch o.Stream {
	case Combined, Stdout, Stderr:
		return nil
	default:
		return invalid("output stream", "is unknown")
	}
}
