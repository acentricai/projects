package remote

import (
	"context"
	"io"
	"sync"
	"sync/atomic"

	m "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/transport"
)

// An explicit endFrame distinguishes successful completion from a truncated
// transfer. File contents and output never pass through the metadata codec.
func sendChunks(ctx context.Context, w io.Writer, src io.Reader) error {
	// Reserve the prefix so each nonempty chunk needs only one stream write.
	frame := make([]byte, headerSize+chunkSize)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := src.Read(frame[headerSize:])
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if n > 0 {
			putHeader(frame, dataFrame, n)
			if _, writeErr := w.Write(frame[:headerSize+n]); writeErr != nil {
				return writeErr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func sendReader(ctx context.Context, w io.Writer, r io.ReadCloser, err error) error {
	if err != nil {
		return err
	}
	defer r.Close()
	if err := writeValue(w, struct{}{}); err != nil {
		return err
	}
	if err := sendChunks(ctx, w, r); err != nil {
		return err
	}
	return writeFrame(w, endFrame, nil)
}

type chunks struct {
	frames  frameReader
	src     io.Reader
	pending []byte
	err     error
}

func (r *chunks) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(r.pending) == 0 && r.err == nil {
		kind, data, err := r.frames.reply(r.src)
		switch {
		case err != nil:
			r.err = err
		case kind == endFrame:
			r.err = io.EOF
		case kind == dataFrame:
			r.pending = data
		default:
			r.err = invalid("expected stream data")
		}
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, r.err
}

type download struct {
	op     *operation
	data   chunks
	mu     sync.Mutex
	once   sync.Once
	closed atomic.Bool
}

func (r *download) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	if err := r.op.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.data.Read(p)
	if err == io.EOF {
		r.once.Do(r.op.finish)
		return n, err
	}
	return n, r.op.err(err)
}

func (r *download) Close() error {
	r.closed.Store(true)
	r.once.Do(func() {
		r.op.stop()
		r.op.Reset()
	})
	return nil
}

func (c *machineAPI) download(ctx context.Context, q request) (io.ReadCloser, error) {
	op, err := c.begin(ctx, q)
	if err != nil {
		return nil, err
	}
	if err := op.err(readValue(op, &struct{}{})); err != nil {
		op.finish()
		return nil, err
	}
	return &download{op: op, data: chunks{src: op}}, nil
}

func (c *machineAPI) OpenOutput(ctx context.Context, id m.CommandID, opts m.OutputOptions) (io.ReadCloser, error) {
	return c.download(ctx, request{Op: "output", ID: id, Output: opts})
}

func (c *machineAPI) OpenFile(ctx context.Context, path string, offset int64) (io.ReadCloser, error) {
	return c.download(ctx, request{Op: "read", Path: path, Offset: offset})
}

// The first Read signals that the daemon opened the destination. A failed
// open returns its error without consuming any caller-owned source bytes.
type upload struct {
	chunks
	dst io.Writer
}

func (u *upload) Read(p []byte) (int, error) {
	if u.dst != nil {
		if err := writeValue(u.dst, struct{}{}); err != nil {
			return 0, err
		}
		u.dst = nil
	}
	return u.chunks.Read(p)
}

func receiveFile(ctx context.Context, d m.Files, st transport.Stream, q request) error {
	var opts m.WriteOptions
	if v := q.Unchanged; v != nil {
		opts.Unchanged = &m.FileInfo{Size: v.Size, ModTime: v.ModTime}
	}
	src := &upload{chunks: chunks{src: st}, dst: st}
	info, err := d.WriteFile(ctx, q.Path, src, opts)
	if err != nil {
		return err
	}
	if src.err != io.EOF {
		return invalid("incomplete upload")
	}
	return writeValue(st, info)
}

func (c *machineAPI) WriteFile(ctx context.Context, path string, src io.Reader, opts m.WriteOptions) (m.FileInfo, error) {
	var info m.FileInfo
	if src == nil {
		return info, invalid("missing file source")
	}
	q := request{Op: "write", Path: path}
	if v := opts.Unchanged; v != nil {
		q.Unchanged = &fileVersion{Size: v.Size, ModTime: v.ModTime}
	}
	op, err := c.begin(ctx, q)
	if err != nil {
		return info, err
	}
	defer op.finish()
	if err := op.err(readValue(op, &struct{}{})); err != nil {
		return info, err
	}
	// Read the final status concurrently. A destination failure can arrive
	// while the sender is blocked waiting for more flow-control credit.
	result := make(chan error, 1)
	go func() {
		err := readValue(op, &info)
		if err != nil {
			op.Reset()
		}
		result <- err
	}()
	err = sendChunks(ctx, op, src)
	if err == nil {
		err = writeFrame(op, endFrame, nil)
	}
	if err != nil {
		op.Reset()
	}
	status := <-result
	if ctx.Err() != nil {
		return m.FileInfo{}, ctx.Err()
	}
	if err != nil {
		if _, ok := status.(*remoteError); !ok {
			return m.FileInfo{}, op.err(err)
		}
	}
	if err := op.err(status); err != nil {
		return m.FileInfo{}, err
	}
	return info, nil
}
