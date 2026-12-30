//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	machines "github.com/acentricai/projects/internal/link"
)

var _ machines.Files = (*Daemon)(nil)

// Resolve ~ on the machine. Leave symlinks and .. to the OS so that, for
// example, "link/../file" is relative to the target's parent.
func machinePath(ctx context.Context, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := machines.ValidatePath(path); err != nil {
		return "", err
	}
	if path[0] == '/' {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil || !strings.HasPrefix(home, "/") {
		return "", fmt.Errorf("%w: no absolute home directory", machines.ErrUnavailable)
	}
	return home + path[1:], nil
}

// Preserve the OS error and path for local callers as well as the category
// used by clients across machines.
func fileError(err error) error {
	var kind error
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		kind = machines.ErrNotFound
	case errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.EROFS):
		kind = machines.ErrDenied
	case errors.Is(err, fs.ErrExist), errors.Is(err, syscall.ENOTEMPTY):
		kind = machines.ErrConflict
	case errors.Is(err, fs.ErrInvalid), errors.Is(err, syscall.EINVAL),
		errors.Is(err, syscall.ENOTDIR), errors.Is(err, syscall.EISDIR),
		errors.Is(err, syscall.ELOOP), errors.Is(err, syscall.ENXIO):
		kind = machines.ErrInvalid
	default:
		kind = machines.ErrUnavailable
	}
	return fmt.Errorf("%w: %w", kind, err)
}

// Check the opened descriptor before reading or truncating it. O_NONBLOCK
// prevents an accidental FIFO open from hanging the daemon.
func openRegular(path string, flags int) (*os.File, error) {
	// A new file gets the permissions the daemon's umask leaves, like a
	// file made by any other program of this user.
	f, err := os.OpenFile(path, flags|syscall.O_NONBLOCK, 0666)
	if err != nil {
		return nil, fileError(err)
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, fileError(err)
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%w: %s: expected a regular file", machines.ErrInvalid, path)
	}
	return f, nil
}

type fileReader struct {
	ctx  context.Context
	file *os.File
}

func (r *fileReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.file.Read(p)
	if err == nil || err == io.EOF {
		return n, err
	}
	return n, fileError(err)
}

func (r *fileReader) Close() error { return fileError(r.file.Close()) }

// OpenFile follows links and starts at offset, including at or beyond EOF.
func (d *Daemon) OpenFile(ctx context.Context, path string, offset int64) (io.ReadCloser, error) {
	name, err := machinePath(ctx, path)
	if err != nil {
		return nil, err
	}
	if offset < 0 {
		return nil, fmt.Errorf("%w: negative file offset", machines.ErrInvalid)
	}
	f, err := openRegular(name, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		f.Close()
		return nil, fileError(err)
	}
	return &fileReader{ctx: ctx, file: f}, nil
}

// WriteFile takes in all of src and only then replaces the content of the
// destination. A source that fails, a canceled call or a lost connection
// therefore leaves the destination as it was. The file itself is kept, with
// its permissions, hard links and mounts. Symlinks are followed. The caller
// retains ownership of src.
func (d *Daemon) WriteFile(ctx context.Context, path string, src io.Reader, opts machines.WriteOptions) (machines.FileInfo, error) {
	var none machines.FileInfo
	name, err := machinePath(ctx, path)
	if err != nil {
		return none, err
	}
	if src == nil {
		return none, fmt.Errorf("%w: missing file source", machines.ErrInvalid)
	}
	// Report a destination that cannot be written before reading any of src.
	if err := writable(name, opts.Unchanged); err != nil {
		return none, err
	}
	// The content waits in the private state directory, in a file that has
	// no name once it is open, so nothing is left behind if the daemon stops.
	staged, err := os.CreateTemp(filepath.Dir(d.root), "write-")
	if err != nil {
		return none, fileError(err)
	}
	defer staged.Close()
	if err := os.Remove(staged.Name()); err != nil {
		return none, fileError(err)
	}
	if err := writeStream(ctx, staged, src); err != nil {
		return none, err
	}
	if _, err := staged.Seek(0, io.SeekStart); err != nil {
		return none, fileError(err)
	}

	flags := os.O_WRONLY | os.O_CREATE
	if opts.Unchanged != nil {
		flags = os.O_WRONLY // A file that is gone has changed.
	}
	f, err := openRegular(name, flags)
	if errors.Is(err, machines.ErrNotFound) && opts.Unchanged != nil {
		return none, changed(name)
	}
	if err != nil {
		return none, err
	}
	defer f.Close()
	// The upload took time. Compare the file that is now open.
	before, err := f.Stat()
	if err != nil {
		return none, fileError(err)
	}
	if !unchanged(before, opts.Unchanged) {
		return none, changed(name)
	}
	// Replacing the content is the one step that cannot be undone. Do not
	// start it when the volume plainly lacks room for the larger file.
	incoming, err := staged.Stat()
	if err != nil {
		return none, fileError(err)
	}
	var volume unix.Statfs_t
	if grow := incoming.Size() - before.Size(); grow > 0 && unix.Fstatfs(int(f.Fd()), &volume) == nil &&
		uint64(grow) > uint64(volume.Bavail)*uint64(volume.Bsize) {
		return none, fmt.Errorf("%w: %s: %w", machines.ErrUnavailable, name, syscall.ENOSPC)
	}
	if err := f.Truncate(0); err != nil {
		return none, fileError(err)
	}
	// From here the write runs to its end, so a cancellation cannot leave
	// half of the new content behind.
	if _, err := io.Copy(f, staged); err != nil {
		return none, fileError(err)
	}
	fi, err := f.Stat()
	if err != nil {
		return none, fileError(err)
	}
	if err := f.Close(); err != nil {
		return none, fileError(err)
	}
	return machines.FileInfo{Name: filepath.Base(name), Size: fi.Size(), Mode: fi.Mode(), ModTime: fi.ModTime()}, nil
}

// writable checks, without changing anything, that a write to name can
// succeed: an existing regular file that opens for writing, or a missing
// file in a directory that accepts new entries.
func writable(name string, want *machines.FileInfo) error {
	f, err := openRegular(name, os.O_WRONLY)
	if err == nil {
		fi, statErr := f.Stat()
		f.Close()
		if statErr != nil {
			return fileError(statErr)
		}
		if !unchanged(fi, want) {
			return changed(name)
		}
		return nil
	}
	if !errors.Is(err, machines.ErrNotFound) {
		return err
	}
	if want != nil {
		return changed(name)
	}
	// The name may be a link whose target is missing. Check where the file
	// would be created.
	target := name
	if resolved, err := os.Readlink(name); err == nil {
		target = resolved
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(name), target)
		}
	}
	return fileError(unix.Access(filepath.Dir(target), unix.W_OK|unix.X_OK))
}

func unchanged(now fs.FileInfo, want *machines.FileInfo) bool {
	return want == nil || now.Size() == want.Size && now.ModTime().Equal(want.ModTime)
}

func changed(name string) error {
	return fmt.Errorf("%w: %s changed since it was read", machines.ErrConflict, name)
}

// A caller-owned reader can block. Check on both sides of each read so
// cancellation during a read also prevents that chunk from being written.
func writeStream(ctx context.Context, dst *os.File, src io.Reader) error {
	buf := make([]byte, 32<<10)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := src.Read(buf)
		if canceled := ctx.Err(); canceled != nil {
			return canceled
		}
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return fileError(werr)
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

// Stat describes the final directory entry, including dangling links.
func (d *Daemon) Stat(ctx context.Context, path string) (machines.FileInfo, error) {
	name, err := machinePath(ctx, path)
	if err != nil {
		return machines.FileInfo{}, err
	}
	return describeFile(name)
}

func describeFile(name string) (machines.FileInfo, error) {
	fi, err := os.Lstat(name)
	if err != nil {
		return machines.FileInfo{}, fileError(err)
	}
	info := machines.FileInfo{
		Name: fi.Name(), Size: fi.Size(), Mode: fi.Mode(), ModTime: fi.ModTime(),
	}
	if info.IsSymlink() {
		info.LinkTarget, err = os.Readlink(name)
	}
	return info, fileError(err)
}

// ReadDir lists one level in filename order. An entry can disappear between
// the directory read and the metadata lookup.
func (d *Daemon) ReadDir(ctx context.Context, path string) ([]machines.FileInfo, error) {
	name, err := machinePath(ctx, path)
	if err != nil {
		return nil, err
	}
	dir, err := os.OpenFile(name, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fileError(err)
	}
	defer dir.Close()
	entries, err := dir.Readdirnames(-1)
	if err != nil {
		return nil, fileError(err)
	}
	slices.Sort(entries)
	items := make([]machines.FileInfo, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		info, err := describeFile(name + "/" + entry)
		if errors.Is(err, machines.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		items = append(items, info)
	}
	return items, nil
}

// Mkdir creates a single directory under an existing parent, with the
// permissions the daemon's umask leaves.
func (d *Daemon) Mkdir(ctx context.Context, path string) error {
	name, err := machinePath(ctx, path)
	if err != nil {
		return err
	}
	return fileError(os.Mkdir(name, 0777))
}

// Rename uses the machine's native rename semantics on the same filesystem.
func (d *Daemon) Rename(ctx context.Context, from, to string) error {
	oldName, err := machinePath(ctx, from)
	if err != nil {
		return err
	}
	newName, err := machinePath(ctx, to)
	if err != nil {
		return err
	}
	return fileError(os.Rename(oldName, newName))
}

// Remove removes the entry itself. Directories must be empty.
func (d *Daemon) Remove(ctx context.Context, path string) error {
	name, err := machinePath(ctx, path)
	if err != nil {
		return err
	}
	return fileError(os.Remove(name))
}
