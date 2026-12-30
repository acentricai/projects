package messages

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"math"
	"path"
	"strings"
	"time"

	"github.com/acentricai/projects/internal/link"
)

// exportTree writes a directory as a tar archive, through the same Files as single
// files. It includes empty directories and ignored files. It refuses links and
// special files, rather than read something outside of the directory.
func exportTree(ctx context.Context, m link.Files, dir string, dst io.Writer) error {
	if err := link.ValidatePath(dir); err != nil {
		return err
	}
	if dir = strings.TrimRight(dir, "/"); dir == "" {
		dir = "/"
	}
	root, err := m.Stat(ctx, dir)
	if err != nil {
		return err
	}
	if !root.IsDir() {
		return link.ErrInvalid
	}
	tw := tar.NewWriter(dst)
	var walk func(string, string) error
	walk = func(base, prefix string) error {
		entries, err := m.ReadDir(ctx, base)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if !validPath(e.Name) || strings.Contains(e.Name, "/") {
				return link.ErrInvalid
			}
			name, remote := prefix+e.Name, base+"/"+e.Name
			h := &tar.Header{Name: name, Mode: int64(e.Mode.Perm()), ModTime: e.ModTime}
			switch {
			case e.IsDir():
				h.Typeflag = tar.TypeDir
				h.Name += "/"
				if err := tw.WriteHeader(h); err != nil {
					return err
				}
				if err := walk(remote, h.Name); err != nil {
					return err
				}
			case e.Mode.IsRegular():
				h.Typeflag, h.Size = tar.TypeReg, e.Size
				if err := tw.WriteHeader(h); err != nil {
					return err
				}
				r, err := m.OpenFile(ctx, remote, 0)
				if err != nil {
					return err
				}
				n, err := io.Copy(tw, r)
				r.Close()
				if err != nil {
					return err
				}
				if n != e.Size {
					return link.ErrConflict
				}
			default:
				return link.ErrInvalid
			}
		}
		return nil
	}
	if err := walk(dir, ""); err != nil {
		return err
	}
	return tw.Close()
}

func validPath(name string) bool {
	return name != "." && fs.ValidPath(name) && !strings.ContainsAny(name, "\x00\\")
}

func vacant(ctx context.Context, m link.Files, name string) error {
	_, err := m.Stat(ctx, name)
	if err == nil {
		return link.ErrConflict
	}
	if errors.Is(err, link.ErrNotFound) {
		return nil
	}
	return err
}

// importTree only publishes to a new directory. Staging keeps a failed archive
// out of the destination and gives every entry a fresh parent. Never create
// links or restore ownership, device nodes or permissions from the archive.
func importTree(ctx context.Context, m link.Files, dir string, src io.Reader) error {
	dir = strings.TrimRight(dir, "/")
	parent, base := path.Split(dir)
	if link.ValidatePath(dir) != nil || parent == "" || !validPath(base) {
		return link.ErrInvalid
	}
	if err := vacant(ctx, m, dir); err != nil {
		return err
	}
	stage := parent + ".upload-" + rand.Text()
	if err := m.Mkdir(ctx, stage); err != nil {
		return err
	}
	created := []string{stage}
	defer func() {
		if len(created) == 0 {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		for i := len(created) - 1; i >= 0 && cleanup.Err() == nil; i-- {
			_ = m.Remove(cleanup, created[i])
		}
	}()
	dirs := make(map[string]bool)
	err := walkTree(src, func(name string, h *tar.Header, tr io.Reader) error {
		// Accept archives with implicit parent directories. Reject both
		// duplicate file names and a file used as an ancestor.
		prefix := ""
		parts := strings.Split(name, "/")
		for i, part := range parts {
			prefix += part
			target := stage + "/" + prefix
			if i == len(parts)-1 && h.Typeflag == tar.TypeReg {
				if err := vacant(ctx, m, target); err != nil {
					return err
				}
				created = append(created, target)
				if _, err := m.WriteFile(ctx, target, tr, link.WriteOptions{}); err != nil {
					if errors.Is(err, io.ErrUnexpectedEOF) {
						return link.ErrInvalid
					}
					return err
				}
			} else if !dirs[prefix] {
				if err := m.Mkdir(ctx, target); err != nil {
					return err
				}
				dirs[prefix] = true
				created = append(created, target)
			}
			prefix += "/"
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := vacant(ctx, m, dir); err != nil {
		return err
	}
	if err := m.Rename(ctx, stage, dir); err != nil {
		return err
	}
	created = nil
	return nil
}

// walkTree validates the complete archive before a caller publishes its
// staged data. The callback receives normalized relative paths only.
func walkTree(src io.Reader, visit func(string, *tar.Header, io.Reader) error) error {
	entries := map[string]byte{}
	// archive/tar also accepts EOF on any header boundary. For a
	// transfer, require the two 512-byte end blocks written by exportTree.
	input := &io.LimitedReader{R: src, N: math.MaxInt64}
	tr := tar.NewReader(input)
	for {
		before := input.N
		h, err := tr.Next()
		if err == io.EOF {
			if before-input.N < 1024 {
				return link.ErrInvalid
			}
			break
		}
		if err != nil {
			return link.ErrInvalid
		}
		name := strings.TrimPrefix(h.Name, "./")
		if h.Typeflag == tar.TypeDir {
			name = strings.TrimSuffix(name, "/")
			if h.Name == "./" || h.Name == "." {
				continue
			}
		}
		if len(name) > 4096 || !validPath(name) || (h.Typeflag != tar.TypeDir && h.Typeflag != tar.TypeReg) {
			return link.ErrInvalid
		}

		for key := range h.PAXRecords {
			if strings.HasPrefix(key, "GNU.sparse.") {
				return link.ErrInvalid
			}
		}
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if entries[parent] == tar.TypeReg {
				return link.ErrInvalid
			}
			if entries[parent] == tar.TypeDir {
				break
			}
			entries[parent] = tar.TypeDir
		}
		if entries[name] == tar.TypeReg || entries[name] != 0 && h.Typeflag == tar.TypeReg {
			return link.ErrInvalid
		}
		entries[name] = h.Typeflag
		if err := visit(name, h, tr); err != nil {
			return err
		}
	}
	// Validate the end of the request, including tar's optional zero
	// padding. A short HTTP upload must never commit a partial tree.
	var buf [32768]byte
	for {
		n, err := src.Read(buf[:])
		for _, b := range buf[:n] {
			if b != 0 {
				return link.ErrInvalid
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return link.ErrInvalid
		}
	}
	return nil
}
