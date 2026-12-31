//go:build darwin || linux

package daemon

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"time"

	machines "github.com/acentricai/projects/internal/link"
)

// The two exec copy goroutines share one capture order and one byte budget.
type capture struct {
	mu                       sync.Mutex
	combined, stdout, stderr *os.File
	remaining                int64
	counts                   logCounts
	halt                     chan struct{}
	writeErr                 error
}

func newCapture(j job, limit int64) (*capture, error) {
	c := &capture{remaining: limit, halt: make(chan struct{})}
	for name, file := range map[string]**os.File{
		"combined.log": &c.combined, "stdout.log": &c.stdout, "stderr.log": &c.stderr,
	} {
		f, err := os.OpenFile(j.path(name), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
		if err != nil {
			c.close()
			return nil, err
		}
		*file = f
	}
	return c, nil
}

func (c *capture) close() {
	for _, f := range []*os.File{c.combined, c.stdout, c.stderr} {
		if f != nil {
			f.Close()
		}
	}
}

type streamWriter struct {
	c    *capture
	file *os.File
}

func (w streamWriter) Write(p []byte) (int, error) {
	c := w.c
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(p)
	if c.remaining < 0 || c.writeErr != nil {
		return n, nil
	}
	chunk := p[:min(int64(n), c.remaining)]
	_, c.writeErr = c.combined.Write(chunk)
	if c.writeErr == nil {
		_, c.writeErr = w.file.Write(chunk)
		c.counts.add(chunk)
	}
	c.remaining -= int64(n)
	if c.remaining < 0 || c.writeErr != nil {
		// Keep draining until the group stops, even on a full disk.
		close(c.halt)
	}
	return n, nil
}

type logCounts struct{ size, newlines int64 }

func (c *logCounts) add(p []byte) {
	c.size += int64(len(p))
	c.newlines += int64(bytes.Count(p, []byte{'\n'}))
}

// After the writers finish we only need to read the tail. If the supervisor
// was lost or the file length changed, recover the counts from disk.
func summarize(path string, counts logCounts) (*machines.CommandResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() != counts.size {
		counts = logCounts{}
		buf := make([]byte, 64<<10)
		for {
			n, err := f.Read(buf)
			counts.add(buf[:n])
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, err
			}
		}
	}
	result := machines.CommandResult{Bytes: counts.size, Lines: counts.newlines}
	if result.Bytes > 0 {
		result.Tail = make([]byte, min(result.Bytes, machines.MaxTailBytes))
		if _, err := f.ReadAt(result.Tail, result.Bytes-int64(len(result.Tail))); err != nil {
			return nil, err
		}
		if result.Tail[len(result.Tail)-1] != '\n' {
			result.Lines++
		}
	}
	return &result, nil
}

// OpenOutput opens a fixed snapshot or a live tail of one log.
func (d *Daemon) OpenOutput(ctx context.Context, id machines.CommandID, opts machines.OutputOptions) (io.ReadCloser, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	cmd, err := d.WaitCommand(ctx, id, 0)
	if err != nil {
		return nil, err
	}
	name := "combined.log"
	if opts.Stream != machines.Combined {
		name = string(opts.Stream) + ".log"
	}
	j := d.job(id)
	f, err := os.Open(j.path(name))
	if err != nil {
		return nil, err
	}
	file, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if _, err := f.Seek(opts.Offset, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}
	var src io.Reader = f
	if !opts.Follow {
		src = io.LimitReader(f, max(0, file.Size()-opts.Offset))
	}
	return &logReader{
		daemon: d, ctx: ctx, job: j, file: f, src: src, closed: make(chan struct{}),
		follow: opts.Follow && !cmd.State.Done(),
	}, nil
}

type logReader struct {
	daemon *Daemon
	ctx    context.Context
	job    job
	file   *os.File
	src    io.Reader
	closed chan struct{}
	once   sync.Once
	follow bool
}

func (r *logReader) Read(p []byte) (int, error) {
	for {
		select {
		case <-r.ctx.Done():
			return 0, r.ctx.Err()
		case <-r.closed:
			return 0, os.ErrClosed
		default:
		}
		n, err := r.src.Read(p)
		if !r.follow || n > 0 || !errors.Is(err, io.EOF) {
			return n, err
		}
		state, err := r.daemon.snapshot(r.job)
		if err != nil {
			return 0, err
		}
		if state.Command.State.Done() {
			// Final bytes may have landed between EOF and reading the state.
			r.follow = false
			continue
		}
		select {
		case <-r.ctx.Done():
			return 0, r.ctx.Err()
		case <-r.closed:
			return 0, os.ErrClosed
		case <-time.After(pollInterval):
		}
	}
}

func (r *logReader) Close() error {
	var err error
	r.once.Do(func() {
		close(r.closed)
		err = r.file.Close()
	})
	return err
}
