//go:build darwin || linux

package daemon

import (
	"os"
	"path/filepath"
	"syscall"
)

// A managed Host starts commands and terminals in the member's folder,
// without changing the meaning of HOME, ~ or absolute paths.
func (d *Daemon) SetFolder(folder string) { d.folder = folder }

// Hold a shared lock throughout a command or shell, including across Host
// replacements. Expiry takes the exclusive lock before shutting down, so
// starting a command and retiring an idle Host cannot both win.
func Activity(state string, exclusive bool) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(state, "activity"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	mode := syscall.LOCK_SH
	if exclusive {
		mode = syscall.LOCK_EX
	}
	if err = syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
