package link

import (
	"context"
	"io"
	"io/fs"
	"strings"
	"time"
)

// Files operates on absolute or home-relative paths on the machine. Callers
// resolve workspace-relative paths. The transport handles chunking.
type Files interface {
	// OpenFile reads from a byte offset. The caller closes the reader.
	OpenFile(ctx context.Context, path string, offset int64) (io.ReadCloser, error)
	// WriteFile creates a file or replaces its content, consuming src
	// through EOF, and describes the result. The caller owns src. The
	// machine takes in all of src before it touches the file, so a write
	// that fails or is interrupted on the way leaves the file as it was.
	WriteFile(ctx context.Context, path string, src io.Reader, opts WriteOptions) (FileInfo, error)
	// Stat and ReadDir describe symlinks themselves, including their targets.
	Stat(ctx context.Context, path string) (FileInfo, error)
	ReadDir(ctx context.Context, path string) ([]FileInfo, error)
	Mkdir(ctx context.Context, path string) error
	Rename(ctx context.Context, from, to string) error
	// Remove deletes a file, symlink or empty directory.
	Remove(ctx context.Context, path string) error
}

// WriteOptions adjusts WriteFile. The zero value replaces whatever is there.
type WriteOptions struct {
	// Unchanged makes the write conditional. Unless the file still has the
	// size and modification time of this FileInfo, the write fails with
	// ErrConflict and leaves the file alone. Pass what the last WriteFile
	// returned, or what Stat reported. For a symbolic link, pass the
	// FileInfo of the file it points to, since that is the file written.
	Unchanged *FileInfo
}

// ValidatePath recognizes absolute and home-relative paths on the remote host.
// It leaves resolution, symlinks and access checks to that machine.
func ValidatePath(path string) error {
	if strings.ContainsRune(path, 0) {
		return invalid("path", "cannot contain NUL")
	}
	if path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, "/") {
		return nil
	}
	return invalid("path", "must be absolute or relative to ~")
}

// FileInfo describes an entry without reading the file contents.
type FileInfo struct {
	Name       string
	Size       int64 // Bytes.
	Mode       fs.FileMode
	ModTime    time.Time
	LinkTarget string // As stored on the machine, possibly relative.
}

// IsDir reports whether this entry is a directory.
func (f FileInfo) IsDir() bool { return f.Mode.IsDir() }

// IsSymlink reports whether this entry is a symbolic link.
func (f FileInfo) IsSymlink() bool { return f.Mode&fs.ModeSymlink != 0 }
