//go:build darwin || linux

package connection

import (
	"crypto/rand"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/acentricai/projects/internal/link"
	"golang.org/x/sys/unix"
)

func folderPath(raw string) (string, error) {
	if raw == "" || raw == "~" || strings.HasPrefix(raw, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		raw = home + strings.TrimPrefix(raw, "~")
	} else if !filepath.IsAbs(raw) {
		if !filepath.IsLocal(raw) || filepath.Clean(raw) == "." {
			return "", link.ErrInvalid
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		raw = filepath.Join(home, "Acentric", raw)
	}
	if !filepath.IsAbs(raw) || strings.IndexByte(raw, 0) >= 0 {
		return "", link.ErrInvalid
	}
	if raw = strings.TrimRight(raw, "/"); raw == "" {
		raw = "/"
	}
	return raw, nil
}

// The folder must stay empty for git clone. An extended attribute plus
// the directory identity distinguishes our directory from a replacement,
// including on filesystems that immediately reuse inode numbers. Without
// extended attributes we still run there, but never offer to delete it.
const ownership = "user.projects.folder"

type owner struct {
	Token  string `json:"token"`
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
}

func identify(path string) (owner, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return owner{}, err
	}
	if !info.IsDir() {
		return owner{}, link.ErrInvalid
	}
	var data [64]byte
	n, err := unix.Lgetxattr(path, ownership, data[:])
	if err != nil || n > len(data) {
		return owner{}, link.ErrInvalid
	}
	stat := info.Sys().(*syscall.Stat_t)
	return owner{string(data[:n]), uint64(stat.Dev), stat.Ino}, nil
}

func managed(name string) bool {
	return name != "" && name != "~" && !strings.HasPrefix(name, "~/") && !filepath.IsAbs(name)
}

func createFolder(path, name string) (*owner, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}
	if err := os.Mkdir(path, 0755); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, link.ErrInvalid
		}
		return nil, nil
	}
	if !managed(name) {
		return nil, nil
	}
	if canonical, err := filepath.EvalSymlinks(path); err != nil || canonical != path {
		return nil, nil
	}
	token := rand.Text()
	if unix.Lsetxattr(path, ownership, []byte(token), unix.XATTR_CREATE) != nil {
		return nil, nil
	}
	id, err := identify(path)
	if err != nil || id.Token != token {
		return nil, nil
	}
	return &id, nil
}

func (c *Connection) deletable(m *member) bool {
	// No original relative name was recorded on older connections. They
	// could also claim a newly created absolute path, so keep those folders.
	if m.Owner == nil || !managed(m.Name) {
		return false
	}
	if canonical, err := filepath.EvalSymlinks(m.Folder); err != nil || canonical != m.Folder {
		return false
	}
	if id, err := identify(m.Folder); err != nil || id != *m.Owner {
		return false
	}
	for _, other := range c.members {
		if other == m {
			continue
		}
		// Removing a symlink underneath our folder could break another
		// member’s path even when its destination is elsewhere.
		if strings.HasPrefix(other.Folder, m.Folder+"/") {
			return false
		}
		path, err := filepath.EvalSymlinks(other.Folder)
		if err != nil {
			return false
		}
		// Also recognize symlink aliases and case-insensitive filesystems.
		for {
			var st syscall.Stat_t
			if syscall.Stat(path, &st) != nil || uint64(st.Dev) == m.Owner.Device && st.Ino == m.Owner.Inode {
				return false
			}
			if path == "/" {
				break
			}
			path = filepath.Dir(path)
		}
	}
	return true
}

func (c *Connection) removeFolder(m *member) error {
	if !c.deletable(m) {
		return nil
	}
	// Move aside and recheck before recursing, so swapping a directory at
	// the old name cannot turn removal into a deletion of its replacement.
	parent, err := os.OpenRoot(filepath.Dir(m.Folder))
	if err != nil {
		return err
	}
	defer parent.Close()
	base := filepath.Base(m.Folder)
	trash := ".removing-" + rand.Text()
	if err = parent.Rename(base, trash); err != nil {
		return err
	}
	if id, err := identify(filepath.Join(filepath.Dir(m.Folder), trash)); err != nil || id != *m.Owner {
		if _, err := parent.Lstat(base); errors.Is(err, os.ErrNotExist) {
			_ = parent.Rename(trash, base)
		}
		return link.ErrConflict
	}
	return parent.RemoveAll(trash)
}

// Distinct ranges even for stopped Hosts; prefer ports below the usual
// ephemeral range. Check all ten against local listeners before assigning.
func (c *Connection) allocate() (uint16, error) {
	used := make(map[int]bool)
	for _, m := range c.members {
		used[int(m.Port)] = true
	}
	for first := 3000; first+9 <= 65535; first += 10 {
		if used[first] {
			continue
		}
		free := true
		for p := first; p < first+10; p++ {
			ln, err := net.Listen("tcp", ":"+strconv.Itoa(p))
			if err != nil {
				free = false
				break
			}
			ln.Close()
		}
		if free {
			return uint16(first), nil
		}
	}
	return 0, link.ErrUnavailable
}
