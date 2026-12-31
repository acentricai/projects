package commands

import (
	"context"
	"fmt"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/show"
)

// Result is ready for a provider tool result. Only these fields go to the
// model. The surrounding receipt belongs to the runtime.
type Result struct {
	Text    string  `json:"text"`
	Images  []Image `json:"images,omitempty"`
	IsError bool    `json:"isError"`
}

type Receipt struct {
	// Outcome and Output keep background notices independent of the foreground heading.
	Outcome, Output string     `json:"-"`
	ID              id.Command `json:"id"`
	Ref             string     `json:"ref"`
	Background      bool       `json:"background"`
	Notify          bool       `json:"notify"`
	Result          Result     `json:"result"`
}

const (
	outputLimit  = 16 << 10
	previewLimit = 2 << 10
)

func receipt(st Status) Receipt {
	return Receipt{ID: st.ID, Ref: fmt.Sprintf("b%d", st.Number), Notify: st.Background()}
}

func (s *Service) prefix(ctx context.Context, id id.Command, n int64) ([]byte, error) {
	r, err := s.OpenOutput(ctx, id, link.OutputOptions{})
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(io.LimitReader(r, n))
}

func text(data []byte) string {
	return strings.ToValidUTF8(string(data), "�")
}

func (s *Service) Running(ctx context.Context, st Status) Receipt {
	out := receipt(st)
	out.Background = true
	msg := "Started in background"
	switch st.Mode {
	case Recovered:
		msg = "Moved to background after restart"
	case Interrupted:
		msg = "Moved to background for new input"
	case WaitElapsed:
		msg = "Wait ended, moved to background"
	}
	if st.Command.State == Dispatching {
		msg = "Dispatch pending in background"
	}
	if st.Problem == OutcomeUnknown {
		msg = "Outcome unknown. Checking by command ID in the background. Do not repeat this command."
	}
	out.Result.Text = fmt.Sprintf("[%s] %s", out.Ref, msg)
	if st.Done() {
		out.Result.Text += " (already finished)"
	}
	if !out.Notify {
		out.Result.Text += " (notification off)"
	}
	if st.Command.LogPath != "" {
		if !st.Done() && path.IsAbs(st.Command.LogPath) {
			file := path.Join(path.Dir(st.Command.LogPath), "files", "bash.pid")
			out.Result.Text += "\nPID file: " + file
		}
		out.Result.Text += "\nLog: " + st.Command.LogPath
	}
	// Never let an optional preview delay explicit detachment or steering.
	if st.Mode == WaitElapsed && !st.Done() && st.Command.LogPath != "" {
		preview, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if path.IsAbs(st.Command.LogPath) {
			if pid := s.pid(preview, st); pid != "" {
				out.Result.Text += "\nBash PID and process group: " + pid
			}
		}
		b, err := s.prefix(preview, st.ID, previewLimit)
		if err != nil && ctx.Err() == nil {
			// A slow Host can finish while the log stream is opening.
			// Its summary is already local, with no additional round trip.
			if now, _ := s.Wait(ctx, st.ID, 0); now.Command.Result != nil {
				tail := now.Command.Result.Tail
				b = tail[max(0, len(tail)-previewLimit):]
			}
		}
		if len(b) > 0 {
			out.Result.Text += "\n\n" + text(b)
		}
	}
	return out
}

// An optional PID lookup shares the preview budget. Never hold up direct
// steering or a zero-wait background launch to obtain this snapshot.
func (s *Service) pid(ctx context.Context, st Status) string {
	lease, err := s.machines.AcquireReady(ctx, st.Machine)
	if err != nil {
		return ""
	}
	defer lease.Release()
	file, err := lease.Machine.OpenFile(ctx, path.Join(path.Dir(st.Command.LogPath), "files", "bash.pid"), 0)
	if err != nil {
		return ""
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, 16))
	if err != nil {
		return ""
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 32)
	if err != nil || n <= 1 {
		return ""
	}
	return strconv.FormatInt(n, 10)
}

func outcome(st Status) (string, bool) {
	c := st.Command
	switch c.State {
	case Failed:
		return "Could not start command (" + st.Problem + ")", true
	case link.Lost:
		msg := "Outcome unknown. Check side effects before retrying."
		if st.Problem == ownerRestart {
			msg = "The owner requested a restart of this Machine. " + msg
		}
		return msg, true
	case link.Stopped:
		switch c.Result.StoppedBy {
		case link.StopTimeout:
			return "Timed out", true
		case link.StopOutputLimit:
			return "Stopped at the output limit", true
		}
		return "Stopped", true
	case link.Exited:
		if *c.Result.ExitCode == 0 {
			return "Completed", false
		}
		return fmt.Sprintf("Exit code %d", *c.Result.ExitCode), true
	}
	return "Outcome unavailable", true
}

func (s *Service) output(ctx context.Context, st Status) string {
	r := st.Command.Result
	if r.Bytes <= outputLimit && int64(len(r.Tail)) == r.Bytes {
		return text(r.Tail)
	}
	// The command summary already contains the last 16 KiB. Retrieve
	// just the missing prefix, even for a multi-megabyte build log.
	tail := r.Tail[max(0, len(r.Tail)-outputLimit/2):]
	n := min(int64(outputLimit/2), r.Bytes-int64(len(tail)))
	head, err := s.prefix(ctx, st.ID, n)
	if err != nil {
		head = nil
	}
	omitted := r.Bytes - int64(len(head)+len(tail))
	if omitted <= 0 {
		return text(append(head, tail...))
	}
	msg := fmt.Sprintf("… %d bytes omitted", omitted)
	if st.Command.LogPath != "" {
		msg += ". Full log: " + st.Command.LogPath
	}
	return text(head) + "\n[" + msg + "]\n" + text(tail)
}

// Finished renders a completed command, including any shown images.
func (s *Service) Finished(ctx context.Context, st Status) Receipt {
	out := receipt(st)
	msg, failed := outcome(st)
	out.Outcome = msg
	out.Result.IsError = failed
	out.Result.Text = fmt.Sprintf("[%s] %s", out.Ref, msg)
	r := st.Command.Result
	if r == nil {
		return out
	}
	out.Result.Text += " (" + r.Duration.Round(time.Millisecond).String() + ")"
	out.Output = s.output(ctx, st)
	// Inspect the saved listing first. A PID file alone is not a request
	// to reconnect or wake compute.
	if slices.ContainsFunc(r.Files, func(file link.CommandFile) bool { return show.Marked(file.Path) }) {
		images, err := s.images(ctx, st)
		if err != nil {
			out.Output += "\n[Could not retrieve shown images.]"
			out.Result.IsError = true
		} else {
			out.Result.Images = images
		}
	}
	if out.Output != "" {
		out.Result.Text += "\n\n" + out.Output
	}
	return out
}

func (s *Service) images(ctx context.Context, st Status) ([]Image, error) {
	read, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	lease, err := s.machines.AcquireReady(read, st.Machine)
	if err != nil {
		return nil, err
	}
	defer lease.Release()
	return collect(read, lease.Machine, st.Command)
}
