package host

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/acentricai/projects/host/internal/daemon"
)

// Keep a stable address for tools in commands, terminals and long-running
// scripts. The daemon chooses a new private socket directory on Host restart.
type linkedHost struct {
	*daemon.Daemon
	dir     string
	mu      sync.Mutex
	current map[string]*linkedListener
}

type linkedListener struct {
	net.Listener
	owner *linkedHost
	name  string
}

func (h *linkedHost) Listen(ctx context.Context, name string) (net.Listener, error) {
	if name != "tools" && name != "network" {
		return h.Daemon.Listen(ctx, name)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	ln, err := h.Daemon.Listen(ctx, name)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(h.dir, name+".sock")
	// A stopped process may have left this link behind.
	if err = publish(path, ln.Addr().String()); err != nil {
		ln.Close()
		return nil, err
	}
	// curl needs the literal socket path to fit sockaddr_un. For long or
	// URL-unsafe state paths use the daemon's short private address instead.
	if name == "network" && (len(path) > 103 || strings.ContainsAny(path, " \t\r\n?#%")) {
		if err = os.Setenv("PROJECT_PROXY", "socks5h://localhost"+ln.Addr().String()); err != nil {
			ln.Close()
			return nil, err
		}
	}
	if h.current == nil {
		h.current = make(map[string]*linkedListener)
	}
	h.current[name] = &linkedListener{ln, h, name}
	return h.current[name], nil
}

func publish(path, target string) error {
	tmp, err := os.MkdirTemp(filepath.Dir(path), ".socket-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	link := filepath.Join(tmp, filepath.Base(path))
	if err = os.Symlink(target, link); err != nil {
		return err
	}
	defer os.Remove(link)
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink == 0 {
		return errors.New("endpoint socket path is occupied")
	}
	return os.Rename(link, path)
}

func (l *linkedListener) Close() error {
	h := l.owner
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.current[l.name] == l {
		path := filepath.Join(h.dir, l.name+".sock")
		if target, err := os.Readlink(path); err == nil && target == l.Addr().String() {
			_ = os.Remove(path)
		}
		delete(h.current, l.name)
	}
	return l.Listener.Close()
}

// ToolsSocket also supports running an installed tools symlink outside a
// command started by Core. Resolve long paths before dialing a Unix socket.
func ToolsSocket() string {
	return endpointSocket("tools")
}

func NetworkSocket() string { return endpointSocket("network") }

func endpointSocket(name string) string {
	path := os.Getenv("TOOLS_SOCKET")
	if path != "" && name != "tools" {
		path = filepath.Join(filepath.Dir(path), name+".sock")
	}
	if path == "" {
		exe, err := os.Executable()
		if err != nil {
			return ""
		}
		// os.Executable can return the bin/tools symlink on macOS.
		exe, err = filepath.EvalSymlinks(exe)
		if err != nil || filepath.Base(filepath.Dir(exe)) != "libexec" {
			return ""
		}
		path = filepath.Join(filepath.Dir(filepath.Dir(exe)), "state", name+".sock")
	}
	if target, err := os.Readlink(path); err == nil && filepath.IsAbs(target) {
		return target
	}
	return path
}
