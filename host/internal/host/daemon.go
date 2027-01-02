//go:build darwin || linux

package host

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/acentricai/projects/host/internal/daemon"
	rm "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
)

// Route is supplied by the provisioner. Address is the local bind address
// for websocket, or the Core URL for reverse-ws.
type Route struct {
	Mode    string `json:"mode"`
	Address string `json:"address"`
}

func validWebSocketPort(u *url.URL) bool {
	if u.Port() == "" {
		return !strings.HasSuffix(u.Host, ":")
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	return err == nil && port > 0
}

func (r Route) Validate() error {
	if r.Mode == "local" && r.Address == "" {
		return nil
	}
	if r.Mode == "reverse-ws" {
		u, err := url.Parse(r.Address)
		if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || strings.Contains(r.Address, "#") || u.ForceQuery ||
			!validWebSocketPort(u) ||
			(u.Scheme != "wss" && !(u.Scheme == "ws" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()))) {
			return errors.New("expected a secure Core WebSocket URL")
		}
		return nil
	}
	if r.Mode != "websocket" {
		return errors.New("expected websocket or reverse-ws")
	}
	host, port, err := net.SplitHostPort(r.Address)
	_, errPort := strconv.ParseUint(port, 10, 16)
	if err != nil || errPort != nil || net.ParseIP(host) == nil {
		return errors.New("listen address must use an IP and port")
	}
	return nil
}

// Registration is returned over the same trusted channel used for setup.
// Only public information leaves the Machine.
type Registration struct {
	ID        rm.MachineID      `json:"id"`
	PublicKey ed25519.PublicKey `json:"public_key"`
	Route
}

type config struct {
	Route
	Core    identity.PeerID `json:"core"`
	Machine rm.MachineID    `json:"machine"`
	Host    identity.PeerID `json:"host"`
}

const configName = "host.json"

// LockState takes the process lock before opening the embedded daemon. Opening it can
// initialize a new identity and start its command retention loop.
func LockState(dir string) (*os.File, error) {
	if !filepath.IsAbs(dir) || dir != filepath.Clean(dir) {
		return nil, errors.New("an absolute, clean state directory is required")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() || fi.Mode().Perm()&0077 != 0 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, errors.New("Host state must be a private directory owned by the service user")
	}
	f, err := os.OpenFile(filepath.Join(dir, "host.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("Host state locked: %w", err)
	}
	return f, nil
}

func load(dir string) (config, error) {
	var c config
	data, err := os.ReadFile(filepath.Join(dir, configName))
	if err != nil {
		return c, err
	}
	if err = json.Unmarshal(data, &c); err != nil {
		return c, err
	}
	return c, c.Validate()
}

func save(dir string, c config) error { return WriteState(dir, configName, c) }

// WriteState atomically replaces a private JSON file under a locked directory.
func WriteState(dir, name string, c any) error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".host-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, name))
}

func soleGrant(clients []identity.TrustedPeer, core identity.PeerID) bool {
	return len(clients) == 1 && clients[0].Peer.ID == core
}

// Initialize is idempotent for one Core, including after a partial install.
// An update cannot silently change the owner or replace an existing identity.
func Initialize(ctx context.Context, dir string, key ed25519.PublicKey, route Route) (Registration, error) {
	var reg Registration
	peer, err := identity.PeerFromKey(key)
	if err != nil {
		return reg, err
	}
	if err = route.Validate(); err != nil {
		return reg, err
	}
	lock, err := LockState(dir)
	if err != nil {
		return reg, err
	}
	defer lock.Close()
	old, err := load(dir)
	first := errors.Is(err, os.ErrNotExist)
	if !first {
		if err != nil {
			return reg, err
		}
		if old.Core != peer.ID {
			return reg, errors.New("Host belongs to another Core")
		}
	}
	d, err := daemon.OpenEmbedded(dir)
	if err != nil {
		return reg, err
	}
	defer d.Close()
	c := config{Route: route, Core: peer.ID, Machine: d.Info().ID, Host: d.Identity().Peer().ID}
	if !first && (c.Host != old.Host || c.Machine != old.Machine) {
		return reg, errors.New("Host identity changed")
	}
	clients, err := d.Identity().TrustedClients(ctx)
	if err != nil {
		return reg, err
	}
	switch {
	case len(clients) == 0 && first:
		if err = d.Identity().TrustClient(ctx, peer, "core"); err != nil {
			return reg, err
		}
	case !soleGrant(clients, peer.ID):
		return reg, errors.New("unexpected or missing Core grant")
	}
	if err = save(dir, c); err != nil {
		return reg, err
	}
	return Registration{ID: c.Machine, PublicKey: d.Identity().Peer().PublicKey, Route: route}, nil
}

// Run serves the Machine API. The service manager starts this
// process on boot. Power management is external to the Host.
func Run(ctx context.Context, dir string, ready io.Writer) error { return run(ctx, dir, ready, "") }
func run(ctx context.Context, dir string, ready io.Writer, folder string) error {
	lock, err := LockState(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	c, err := load(dir)
	if err != nil {
		return fmt.Errorf("load Host configuration: %w", err)
	}
	embedded, err := daemon.OpenEmbedded(dir)
	if err != nil {
		return err
	}
	embedded.SetFolder(folder)
	d := &linkedHost{Daemon: embedded, dir: dir}
	defer d.Close()
	clients, err := d.Identity().TrustedClients(ctx)
	if err != nil {
		return err
	}
	if c.Machine != d.Info().ID || c.Host != d.Identity().Peer().ID || !soleGrant(clients, c.Core) {
		return errors.New("Host identity or Core grant does not match configuration")
	}
	var ln net.Listener
	if c.Mode != "reverse-ws" {
		if c.Mode == "local" {
			// Only the connection needs this address. Keep it private and short
			// even when a member's state path would exceed sockaddr_un.
			sockets, err := os.MkdirTemp("/tmp", "projects-host-")
			if err != nil {
				return err
			}
			defer os.RemoveAll(sockets)
			ln, err = net.Listen("unix", filepath.Join(sockets, "link.sock"))
			if err != nil {
				return err
			}
		} else {
			ln, err = net.Listen("tcp", c.Address)
		}
		if err != nil {
			return err
		}
		defer ln.Close()
		c.Address = ln.Addr().String()
	}
	// This record describes the active route, not a connected Core.
	if err = json.NewEncoder(ready).Encode(c.Route); err != nil {
		return err
	}
	if ln != nil {
		return serveWebSocket(ctx, ln, d)
	}
	return maintainWebSocket(ctx, c, d)
}

// Service prepares this process to run one Host.
func Service(ctx context.Context, state string, ready io.Writer, folder string, port uint16) error {
	if err := PrepareEnvironment(ctx); err != nil {
		return err
	}
	if err := os.Setenv("TOOLS_SOCKET", filepath.Join(state, "tools.sock")); err != nil {
		return err
	}
	if err := os.Setenv("PROJECT_PROXY", "socks5h://localhost"+filepath.Join(state, "network.sock")); err != nil {
		return err
	}
	if folder != "" {
		if err := os.Chdir(folder); err != nil {
			return err
		}
		if err := os.Setenv("PORT", strconv.Itoa(int(port))); err != nil {
			return err
		}
	}
	return run(ctx, state, ready, folder)
}
